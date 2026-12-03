package messaging

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math/rand"
	"sort"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/config"
	"github.com/fastclaw-ai/weclaw/internal/store"
)

const (
	oxyzPlanPromptBudget = 45 * time.Second
	oxyzDriftBudget      = 45 * time.Second
	oxyzRetellBudget     = 45 * time.Second
	oxyzRetellMinAge     = 30 * 24 * time.Hour
	oxyzRetellMaxVersion = 3
	oxyzRetellDailyCap   = 2
)

// StartOXYZNightly 运行 Z 轴明日推演、Y 轴次日初值与每周 O 轴微调。
// 只在陪聊用户有历史时运行；与 Vibe / 工具链路无交集。
func StartOXYZNightly(ctx context.Context, db *store.DB, agentFor func(int64) agent.Agent, loc *time.Location, retell bool, lifeCfg config.LifeConfig) {
	if db == nil || agentFor == nil {
		return
	}
	if loc == nil {
		loc = time.Local
	}
	go func() {
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runNightlyOnce(ctx, db, agentFor, loc, retell, lifeCfg)
			}
		}
	}()
}

func runNightlyOnce(ctx context.Context, db *store.DB, agentFor func(int64) agent.Agent, loc *time.Location, retell bool, lifeCfg config.LifeConfig) {
	now := time.Now().In(loc)
	if now.Hour() < 4 {
		return
	}
	users, err := db.ListArchiveUsers()
	if err != nil {
		log.Printf("[oxyz-nightly] list users failed: %v", err)
		return
	}
	today := now.Format("2006-01-02")
	_, week := now.ISOWeek()
	weekKey := fmt.Sprintf("%d-W%02d", now.Year(), week)
	for _, user := range users {
		ag := agentFor(user.AccountID)
		chatter, ok := ag.(agent.CleanChatter)
		if !ok || chatter == nil {
			continue
		}
		// P1 order: settle economy before z_plan so z_plan sees today's wallet.
		preOutcome := runLifePreSettle(ctx, db, lifeCfg, user.AccountID, user.UserID, now)
		if !db.OXYZJobDone(user.AccountID, user.UserID, "z_plan", today) {
			if _, ok, _ := db.GetAgentOrigin(user.AccountID, user.UserID); !ok {
				_ = db.MarkOXYZJob(user.AccountID, user.UserID, "z_plan", today, "skipped")
			} else if err := runZPlan(db, chatter, user.AccountID, user.UserID, now, today, nil); err != nil {
				log.Printf("[oxyz-nightly] z_plan failed for %s: %v", user.UserID, err)
			} else {
				_ = db.MarkOXYZJob(user.AccountID, user.UserID, "z_plan", today, "done")
			}
		} else if !db.OXYZJobDone(user.AccountID, user.UserID, "life_backfill", today) {
			// 旧版本可能在生活底座落库前就完成 z_plan；当天补一次 profile/schedule，
			// 但不重写 Z 事件，避免重复。
			if _, hasProfile, _ := db.GetLifeProfile(user.AccountID, user.UserID); !hasProfile {
				if _, ok, _ := db.GetAgentOrigin(user.AccountID, user.UserID); !ok {
					_ = db.MarkOXYZJob(user.AccountID, user.UserID, "life_backfill", today, "skipped")
				} else if err := runZPlanBackfill(db, chatter, user.AccountID, user.UserID, now, today, nil); err != nil {
					log.Printf("[oxyz-nightly] life backfill failed for %s: %v", user.UserID, err)
				} else {
					log.Printf("[oxyz-nightly] life backfill done for %s", user.UserID)
				}
				_ = db.MarkOXYZJob(user.AccountID, user.UserID, "life_backfill", today, "done")
			}
		}
		advanceZEventLifecycle(db, user.AccountID, user.UserID, now)
		if !db.OXYZJobDone(user.AccountID, user.UserID, "y_next", today) {
			if err := runYNext(db, user.AccountID, user.UserID, now); err == nil {
				_ = db.MarkOXYZJob(user.AccountID, user.UserID, "y_next", today, "done")
			}
		}
		// P1 order: post-tick modules run after z_plan/y_next; economy already
		// ran in pre-settle. Record the combined result for degraded recovery.
		postOutcome := runLifePostTick(ctx, db, lifeCfg, user.AccountID, user.UserID, now)
		recordLifeTickResult(db, user.AccountID, user.UserID, lifeTickOutcome{
			OK:         preOutcome.OK && postOutcome.OK,
			Productive: preOutcome.Productive || postOutcome.Productive,
		}, now)
		if retell && !db.OXYZJobDone(user.AccountID, user.UserID, "retell", today) {
			if _, ok, _ := db.GetAgentOrigin(user.AccountID, user.UserID); !ok {
				_ = db.MarkOXYZJob(user.AccountID, user.UserID, "retell", today, "skipped")
			} else if err := runRetell(db, chatter, user.AccountID, user.UserID, now); err != nil {
				log.Printf("[oxyz-nightly] retell failed for %s: %v", user.UserID, err)
			} else {
				_ = db.MarkOXYZJob(user.AccountID, user.UserID, "retell", today, "done")
			}
		}
		if now.Weekday() == time.Monday && !db.OXYZJobDone(user.AccountID, user.UserID, "o_drift", weekKey) {
			if _, ok, _ := db.GetAgentOrigin(user.AccountID, user.UserID); !ok {
				_ = db.MarkOXYZJob(user.AccountID, user.UserID, "o_drift", weekKey, "skipped")
			} else if err := runODrift(db, chatter, user.AccountID, user.UserID, now); err != nil {
				log.Printf("[oxyz-nightly] o_drift failed for %s: %v", user.UserID, err)
			} else {
				_ = db.MarkOXYZJob(user.AccountID, user.UserID, "o_drift", weekKey, "done")
			}
		}
	}
}

type zPlanOutput struct {
	Activity       string `json:"activity"`
	PhysicalEnergy int    `json:"physical_energy"`
	Events         []struct {
		Kind       string `json:"kind"`
		Seed       string `json:"seed"`
		Trigger    string `json:"trigger"`
		Weight     int    `json:"weight"`
		Detail     string `json:"detail"`
		ChainFrom  string `json:"chain_from"`
		ChainHint  string `json:"chain_hint"`
		ChainClose bool   `json:"chain_close"`
	} `json:"events"`
	Profile         *lifeProfileOutput      `json:"profile,omitempty"`
	Schedule        []lifeBlockOutput       `json:"schedule,omitempty"`
	SocialTies      []lifeSocialTieOutput   `json:"social_ties,omitempty"`
	PrivateFacts    []lifePrivateFactOutput `json:"private_facts,omitempty"`
	PrivateResolved []string                `json:"resolved_private_facts,omitempty"`
	Job             *lifeJobOutput          `json:"job,omitempty"`
	Economy         *lifeEconomyOutput      `json:"economy,omitempty"`
}

type lifeSocialTieOutput struct {
	Name         string `json:"name"`
	Role         string `json:"role"`
	Closeness    int    `json:"closeness"`
	Obligation   string `json:"obligation"`
	ObligationAt string `json:"obligation_at"`
	Visibility   string `json:"visibility"`
}

type lifePrivateFactOutput struct {
	Text       string `json:"text"`
	Visibility string `json:"visibility"`
}

type lifeProfileOutput struct {
	WorldKind    string              `json:"world_kind"`
	Roles        []string            `json:"roles"`
	Resources    map[string]string   `json:"resources"`
	Needs        map[string]bool     `json:"needs"`
	Calendar     []lifeHolidayOutput `json:"calendar,omitempty"`
	RoutineHints string              `json:"routine_hints"`
}

type lifeHolidayOutput struct {
	Date string `json:"date"`
	Name string `json:"name"`
}

type lifeBlockOutput struct {
	Start      string `json:"start"`
	End        string `json:"end"`
	Kind       string `json:"kind"`
	Need       string `json:"need"`
	Title      string `json:"title"`
	Location   string `json:"location"`
	EnergyCost int    `json:"energy_cost"`
}

const (
	zPlanCooldownMinDays = 5
	zPlanCooldownMaxDays = 10
	zPlanActivation      = 0.65
	zPlanActiveHourStart = 9
	zPlanActiveHourEnd   = 22
	// Chain TTL is anchored to the chain's first event day, not generation day.
	oxyzChainTTLDays = 3
)

// sampleDailyEventCount 每天真正发生的“大事”条数：0 条 55%、1 条 35%、2 条 10%。
// 约一半日子没有值得写进快照的事件，避免“每天固定爆三条”的机械感。
func sampleDailyEventCount(rng *rand.Rand) int {
	r := randFloat(rng)
	switch {
	case r < 0.55:
		return 0
	case r < 0.90:
		return 1
	default:
		return 2
	}
}

func randFloat(rng *rand.Rand) float64 {
	if rng != nil {
		return rng.Float64()
	}
	return rand.Float64()
}

func randIntn(rng *rand.Rand, n int) int {
	if n <= 0 {
		return 0
	}
	if rng != nil {
		return rng.Intn(n)
	}
	return rand.Intn(n)
}

func randPerm(rng *rand.Rand, n int) []int {
	if rng != nil {
		return rng.Perm(n)
	}
	return rand.Perm(n)
}

// normalizeEventKind 把模型给的类型收敛到稳定集合，冷却才靠得住。
func normalizeEventKind(raw string) string {
	kind := strings.ToLower(strings.TrimSpace(raw))
	switch kind {
	case "work", "study", "family", "social", "health", "weather", "pet", "romance", "money", "home", "life":
		return kind
	}
	switch {
	case strings.Contains(kind, "工作") || strings.Contains(kind, "加班"):
		return "work"
	case strings.Contains(kind, "学习") || strings.Contains(kind, "考试"):
		return "study"
	case strings.Contains(kind, "家"):
		return "family"
	case strings.Contains(kind, "朋友") || strings.Contains(kind, "社交"):
		return "social"
	case strings.Contains(kind, "病") || strings.Contains(kind, "健康"):
		return "health"
	case strings.Contains(kind, "雨") || strings.Contains(kind, "天气"):
		return "weather"
	case strings.Contains(kind, "猫") || strings.Contains(kind, "狗") || strings.Contains(kind, "宠物"):
		return "pet"
	case strings.Contains(kind, "钱"):
		return "money"
	}
	return "life"
}

// zKindCooling：同类事件在冷却期内不再抽中；没有历史则不算冷却。
func zKindCooling(last, triggerDay time.Time, cooldownDays int) bool {
	if last.IsZero() || cooldownDays <= 0 {
		return false
	}
	return triggerDay.Sub(last) < time.Duration(cooldownDays)*24*time.Hour
}

const (
	oxyzChainMaxSteps = 3
)

func openChainsByID(chains []store.OpenEventChain) map[string]store.OpenEventChain {
	out := make(map[string]store.OpenEventChain, len(chains))
	for _, chain := range chains {
		out[chain.ID] = chain
	}
	return out
}

func runZPlan(db *store.DB, chatter agent.CleanChatter, accountID int64, userID string, now time.Time, today string, rng *rand.Rand) error {
	return runZPlanWithEvents(db, chatter, accountID, userID, now, today, rng, true)
}

// runZPlanBackfill rebuilds the life profile/schedule for a day whose z_plan
// already ran under an older build, without inserting duplicate Z events.
func runZPlanBackfill(db *store.DB, chatter agent.CleanChatter, accountID int64, userID string, now time.Time, today string, rng *rand.Rand) error {
	return runZPlanWithEvents(db, chatter, accountID, userID, now, today, rng, false)
}

func runZPlanWithEvents(db *store.DB, chatter agent.CleanChatter, accountID int64, userID string, now time.Time, today string, rng *rand.Rand, withEvents bool) error {
	origin, ok, err := db.GetAgentOrigin(accountID, userID)
	if err != nil || !ok {
		return fmt.Errorf("没有原点")
	}
	zState, _, _ := db.GetZState(accountID, userID)
	recentFact := ""
	if lines, err := db.LastArchiveLines(accountID, userID, 2); err == nil {
		var parts []string
		for _, line := range lines {
			if line.Role != "user" {
				continue
			}
			if text := truncateRunes(strings.TrimSpace(line.Text), 40); text != "" {
				parts = append(parts, text)
			}
		}
		recentFact = strings.Join(parts, "；")
	}
	relationFact := "（无）"
	if relation, ok, _ := db.GetRelationState(accountID, userID); ok {
		relationFact = fmt.Sprintf("认识第%d天", relation.ActiveDays)
	}
	openChains, _ := db.ListOpenEventChains(accountID, userID, today, now)
	chainFact := "（无）"
	if len(openChains) > 0 {
		if blob, err := json.Marshal(openChains); err == nil {
			chainFact = string(blob)
		}
	}
	prompt := fmt.Sprintf(`你在为一位虚拟角色安排生活。参考她的设定、关系与用户最近的状态，生成今天的日程块与 3–5 组未来两天的“生活事件候选”。
设定（隐藏事实）：%s
种族/世界观：%s
底线：%s
今天的状态：%s（体力 %d）
关系：%s
用户最近说过：%s
要求：
- 事件要符合种族与性格，不能出现限制亲密/身体接触的条款；可以用“夜晚”这类意象，不要写“第几夜”。
- kind 只能从 work/study/family/social/health/weather/pet/romance/money/home/life 里选。
- 至少一半是她自己的生活，与用户无关；其余可以自然牵到用户。
- 事件链允许并优先包含至少 1 条正向/温情走向（如“发现了好吃的→留给对方”“被照顾→想分享”），不要全部生成生病、倒霉等负面链。
- 每组事件给一句“seed”（提前铺垫，只写压力/期待，不点破原因）、一句“trigger”（当天发生的具体事）和一句“detail”（谁、在哪、结果的一句话细节）。
- 已有开放事件链（可选延续；chain_from 填链 id，chain_hint 写给下一次的暗示，chain_close 表示结束）：%s
- 用 JSON 输出：{"activity":"上班/加班/休息/出差/在家","physical_energy":60,"events":[{"kind":"work","seed":"…","trigger":"…","detail":"…","weight":1,"chain_from":"","chain_hint":"","chain_close":false}],
  "profile":{"world_kind":"modern_human/deep_sea/custom","roles":["身份"],"resources":{"currency":"货币名"},"needs":{"sleep":true},"calendar":[{"date":"03-21","name":"鲸歌节"}],"routine_hints":"日常线索"},
  "schedule":[{"start":"09:00","end":"12:00","kind":"值班/通勤/吃饭/睡觉（自由命名）","need":"sleep/meal/hydration/work（没有就留空）","title":"短标题","location":"地点","energy_cost":0}],
  "job":{"title":"职位名","kind":"duty","income_cents":800000,"payday_day":10,"work_days":"1,2,3,4,5","start_min":540,"end_min":1080},
  "economy":{"currency":"货币名","daily_cost_cents":8000,"rent_cents":250000,"rent_day":1},
  "social_ties":[{"name":"同事名","role":"同事/朋友/家人","closeness":60,"obligation":"今晚答应陪她去礁群","obligation_at":"2026-12-01 20:00","visibility":"public"}],
  "private_facts":[{"text":"最近在担心一件事","visibility":"familiar"}],
  "resolved_private_facts":["已经解决、应从心事列表移除的旧文本"]}
- profile 必须按她的世界写，不要假设人类上班/通勤/人类货币；needs 必须包含 WorldDict 里明确的身体弱点（如“缺水”→ hydration:true），WorldDict 明确不需要的需求写 false。
- 如果 world_kind 不是 modern_human，calendar 给 2–3 个该世界固定日期的节日（date 用 MM-DD，name 简短，如“鲸歌节”“筑基庆”），不要套用现实公历节日；modern_human 可以留空，系统会用固定公历节日。
- 生成日程、事件和日历时先严格阅读 WorldDict；如果无法判断该物种的生理或社会结构，只写“休息/活动/进食/工作”等抽象日常，不要强行套用人类常识，也不要编造极其生僻的词汇。
- 世界观判断只依据 WorldDict 的 traits（生理/社会特征标签，如“水生/深海/声呐/怕干燥”），不要依据 race 名称做类比。
- schedule 给今天 6–12 个块，覆盖她醒着的时间（至少到 23:00；即使只是自由活动也要有块），start/end 用 HH:MM；每块用 need 标注它满足/消耗的需求；needs=false 的块会被程序丢弃；energy_cost 正数消耗、负数恢复。
- job/economy 只在还没有稳定工作时生成；work_days 用 1-7（周一到周日），start_min/end_min 是当天分钟数；如果她已经有工作，job/economy 可以留空。
- social_ties 给 2–3 个固定关系，名字由你生成；obligation 可空，倾向可爱/无奈的小事（带奶茶、逛礁群），不要写成“老板加班/必须离开主人”的沉重义务；obligation_at 用 YYYY-MM-DD HH:MM 本地时间；如果她的世界当天有节日，obligation 可以自然带过节元素（如挑圣诞礼物），没有就写日常小事；visibility 用 public/familiar/close/secret。
- private_facts 给 0–5 条她自己的心事/隐私，visibility 同上；secret 内容不会进入快照，只会作为“有心事”的氛围。
- 已经解决/不再成立的旧心事，把原文放进 resolved_private_facts，不要继续保留。
- 只输出 JSON。`, origin.BaseTags, origin.WorldDict, origin.AbsoluteAnchors, zState.CurrentActivity, zState.PhysicalEnergy, relationFact, recentFact, chainFact)
	ctx, cancel := context.WithTimeout(context.Background(), oxyzPlanPromptBudget)
	defer cancel()
	raw, err := chatter.ChatClean(ctx, prompt)
	if err != nil {
		return err
	}
	var plan zPlanOutput
	if err := parseJSONObject(raw, &plan); err != nil {
		return err
	}
	if strings.TrimSpace(plan.Activity) == "" {
		plan.Activity = "在家"
	}
	if plan.PhysicalEnergy <= 0 || plan.PhysicalEnergy > 100 {
		plan.PhysicalEnergy = 60
	}
	if err := saveLifePlan(db, accountID, userID, today, plan, now); err != nil {
		log.Printf("[life] save plan failed for %s: %v", userID, err)
	}
	seedDay := now.AddDate(0, 0, 1)
	triggerDay := now.AddDate(0, 0, 2)
	triggerDate := triggerDay.Format("2006-01-02")

	// 同类事件冷却：最近发生过的类型在这几天内不再抽中。
	cooldownFloor := now.AddDate(0, 0, -zPlanCooldownMaxDays).Format("2006-01-02")
	lastByKind := map[string]time.Time{}
	if recentEvents, err := db.ListZEventsSince(accountID, userID, cooldownFloor, "trigger"); err == nil {
		for _, event := range recentEvents {
			kind := normalizeEventKind(event.Kind)
			day, err := time.ParseInLocation("2006-01-02", event.Day, now.Location())
			if err != nil {
				continue
			}
			if day.After(lastByKind[kind]) {
				lastByKind[kind] = day
			}
		}
	}

	count := sampleDailyEventCount(rng)
	var events []store.ZEvent
	usedKinds := map[string]bool{}
	picked := 0
	for _, idx := range randPerm(rng, len(plan.Events)) {
		if picked >= count {
			break
		}
		item := plan.Events[idx]
		kind := normalizeEventKind(item.Kind)
		if usedKinds[kind] || strings.TrimSpace(item.Trigger) == "" {
			continue
		}
		cooldownDays := zPlanCooldownMinDays + randIntn(rng, zPlanCooldownMaxDays-zPlanCooldownMinDays+1)
		if zKindCooling(lastByKind[kind], triggerDay, cooldownDays) {
			continue
		}
		// 到日激活概率：没激活就当今天没有这件事，seed 也不写。
		if randFloat(rng) > zPlanActivation {
			continue
		}
		weight := item.Weight
		if weight <= 0 {
			weight = 1
		}
		hour := zPlanActiveHourStart + randIntn(rng, zPlanActiveHourEnd-zPlanActiveHourStart)
		minute := randIntn(rng, 60)
		activateAt := time.Date(triggerDay.Year(), triggerDay.Month(), triggerDay.Day(), hour, minute, 0, 0, now.Location())
		if strings.TrimSpace(item.Seed) != "" {
			events = append(events, store.ZEvent{
				Day: seedDay.Format("2006-01-02"), Title: truncateRunes(item.Seed, 40), Kind: kind, Stage: "seed", Weight: weight,
			})
		}
		chainID := ""
		chainStep := 0
		chainHint := truncateRunes(strings.TrimSpace(item.ChainHint), 80)
		chainOpen := false
		expiresDay := ""
		if item.ChainFrom != "" {
			if chain, ok := openChainsByID(openChains)[item.ChainFrom]; ok && chain.Step < oxyzChainMaxSteps-1 {
				chainID, chainStep = chain.ID, chain.Step+1
				expiresDay = chain.ExpiresDay
			}
		}
		if chainID == "" && chainHint != "" {
			chainID = fmt.Sprintf("chain-%d-%d", now.UnixNano(), len(events))
			chainStep = 0
			expiresDay = triggerDay.AddDate(0, 0, oxyzChainTTLDays).Format("2006-01-02")
		}
		if chainID != "" {
			chainOpen = !item.ChainClose && chainStep < oxyzChainMaxSteps-1
		}
		events = append(events, store.ZEvent{
			Day: triggerDate, Title: truncateRunes(item.Trigger, 40), Kind: kind, Stage: "trigger",
			Weight: weight, Detail: truncateRunes(item.Detail, 60), ActivateAt: activateAt,
			ChainID: chainID, ChainStep: chainStep, ChainHint: chainHint, ChainOpen: chainOpen, ExpiresDay: expiresDay,
		})
		usedKinds[kind] = true
		picked++
	}
	if withEvents {
		if err := db.InsertZEvents(accountID, userID, events); err != nil {
			return err
		}
	}
	zState.CurrentActivity = plan.Activity
	zState.PhysicalEnergy = plan.PhysicalEnergy
	zState.LastPlanDate = today
	zState.SleepWindow = computeSleepWindow(db, accountID, userID, now)
	log.Printf("[oxyz-nightly] z_plan for %s: %d candidate(s), %d scheduled (events=%v)", userID, len(plan.Events), picked, withEvents)
	return db.SaveZState(accountID, userID, zState)
}

func runYNext(db *store.DB, accountID int64, userID string, now time.Time) error {
	state, ok, _ := db.GetYState(accountID, userID)
	if !ok {
		state = store.YState{Energy: 60}
	}
	state.Energy += 30
	if state.Energy > 100 {
		state.Energy = 100
	}
	state.Valence *= 0.7
	state.ActiveDefense = ""
	state.LastUpdate = now
	return db.SaveYState(accountID, userID, state)
}

// computeSleepWindow 用 7 天滑动窗口统计晚睡：≥4 天凌晨还在聊才认为作息偏移。
func computeSleepWindow(db *store.DB, accountID int64, userID string, now time.Time) string {
	lines, err := db.ArchiveLinesSince(accountID, userID, now.AddDate(0, 0, -7), now, 2000)
	if err != nil {
		return ""
	}
	lateDays := map[string]bool{}
	for _, line := range lines {
		if line.Role != "user" {
			continue
		}
		hour := line.CreatedAt.In(now.Location()).Hour()
		if hour >= 0 && hour < 5 {
			lateDays[line.CreatedAt.In(now.Location()).Format("2006-01-02")] = true
		}
	}
	if len(lateDays) >= 4 {
		return "晚睡（约00:30-08:00）"
	}
	return ""
}

type retellOutput struct {
	Text string `json:"text"`
}

// runRetell 对 >30 天的旧记忆做“重述”：只换她讲述的方式和当时的感受，不改事实；
// 原文永久保留，重述只写 memory_traits.retold_text，注入时优先使用。
func runRetell(db *store.DB, chatter agent.CleanChatter, accountID int64, userID string, now time.Time) error {
	origin, ok, err := db.GetAgentOrigin(accountID, userID)
	if err != nil || !ok {
		return fmt.Errorf("没有原点")
	}
	records, err := db.ListMemoryEntries()
	if err != nil {
		return err
	}
	traits, _ := db.GetMemoryTraits(accountID, userID)
	type candidate struct {
		entry store.MemoryEntry
		age   time.Duration
	}
	var picked []candidate
	for _, record := range records {
		if record.UserID != userID || record.Entry.Source != memorySourceAuto {
			continue
		}
		if record.Entry.Basis == memoryAssistantOnlyBasis {
			continue
		}
		if strings.TrimSpace(record.Entry.Text) == "" {
			continue
		}
		trait := traits[record.Entry.ID]
		if trait.DistortionVersion >= oxyzRetellMaxVersion {
			continue
		}
		age := now.Sub(record.Entry.CreatedAt)
		if age < oxyzRetellMinAge {
			continue
		}
		picked = append(picked, candidate{entry: record.Entry, age: age})
	}
	if len(picked) == 0 {
		return nil
	}
	sort.SliceStable(picked, func(i, j int) bool { return picked[i].entry.CreatedAt.Before(picked[j].entry.CreatedAt) })
	if len(picked) > oxyzRetellDailyCap {
		picked = picked[:oxyzRetellDailyCap]
	}
	yState, _, _ := db.GetYState(accountID, userID)
	defense := inferDefense(true, origin, yState)
	if defense == "" {
		defense = "无"
	}
	relationLine := ""
	if relation, ok, _ := db.GetRelationState(accountID, userID); ok {
		relationLine = fmt.Sprintf("认识第%d天，连续%d天", relation.ActiveDays, relation.StreakDays)
	}
	for _, item := range picked {
		prompt := fmt.Sprintf(`你在回忆一件 %d 天前的旧事。当时记下的是：%s
她的设定：%s
当前的防御机制：%s
关系状态：%s
要求：
- 只改变她讲述这件事的方式和当时的感受；不新增、不删除事实，不提“记忆/系统/数据”。
- 用一句她现在会怎么讲这件事（≤60字），语气符合她的性格和关系。
- 只输出 JSON：{"text":"…"}`, int(item.age.Hours()/24), item.entry.Text, origin.BaseTags, defense, relationLine)
		ctx, cancel := context.WithTimeout(context.Background(), oxyzRetellBudget)
		raw, err := chatter.ChatClean(ctx, prompt)
		cancel()
		if err != nil {
			return err
		}
		var out retellOutput
		if err := parseJSONObject(raw, &out); err != nil {
			continue
		}
		text := strings.TrimSpace(out.Text)
		if text == "" || text == item.entry.Text || violatesAnchors(text, origin.AbsoluteAnchors) {
			continue
		}
		trait := traits[item.entry.ID]
		trait.RetoldText = truncateRunes(text, 80)
		trait.DistortionVersion++
		if err := db.SetMemoryTrait(accountID, userID, item.entry.ID, trait); err != nil {
			return err
		}
		log.Printf("[oxyz-nightly] retold memory %d for %s (v%d)", item.entry.ID, userID, trait.DistortionVersion)
	}
	return nil
}

type driftTrait struct {
	Text   string  `json:"text"`
	Weight float64 `json:"weight"`
}

type oDriftOutput struct {
	Add      []driftTrait `json:"add"`
	Remove   []string     `json:"remove"`
	Severity float64      `json:"severity"`
	Note     string       `json:"note"`
}

func runODrift(db *store.DB, chatter agent.CleanChatter, accountID int64, userID string, now time.Time) error {
	origin, ok, err := db.GetAgentOrigin(accountID, userID)
	if err != nil || !ok {
		return fmt.Errorf("没有原点")
	}
	lines, _ := db.ArchiveLinesSince(accountID, userID, now.AddDate(0, 0, -7), now, 200)
	var samples []string
	for _, line := range lines {
		if line.Role == "user" && strings.TrimSpace(line.Text) != "" {
			samples = append(samples, truncateRunes(line.Text, 80))
			if len(samples) >= 40 {
				break
			}
		}
	}
	if len(samples) < 5 {
		return nil
	}
	prompt := fmt.Sprintf(`你在做角色一致性维护。根据设定与最近一周用户的对话，判断角色是否发生了小的性格漂移。
当前设定：%s
演化特质：%s
底线：%s
最近用户原话：
%s
要求：
- 只输出小的、可累积的演化特质（每条 ≤12 字），最多 2 条；可以提出移除不合适的旧特质。
- 不得违背底线；不得生成限制亲密/身体接触的条款。
- severity 0–1：0.6 以上表示变化明显，需要让角色明天用聊天说出。
- JSON：{"add":[{"text":"…","weight":0.7}],"remove":["…"],"severity":0.2,"note":"明天可以自然说出的一句话"}
- 只输出 JSON。`, origin.BaseTags, origin.EvolvedTraits, origin.AbsoluteAnchors, strings.Join(samples, "\n"))
	ctx, cancel := context.WithTimeout(context.Background(), oxyzDriftBudget)
	defer cancel()
	raw, err := chatter.ChatClean(ctx, prompt)
	if err != nil {
		return err
	}
	var patch oDriftOutput
	if err := parseJSONObject(raw, &patch); err != nil {
		return err
	}
	current := parseEvolvedTraits(origin.EvolvedTraits)
	// 每周衰减 10%，低于 0.3 自动移除。
	decayed := make([]driftTrait, 0, len(current))
	for _, trait := range current {
		weight := trait.Weight * 0.9
		if weight < 0.3 {
			continue
		}
		decayed = append(decayed, driftTrait{Text: trait.Text, Weight: weight})
	}
	for _, remove := range patch.Remove {
		remove = strings.TrimSpace(remove)
		filtered := decayed[:0]
		for _, trait := range decayed {
			if !strings.Contains(trait.Text, remove) {
				filtered = append(filtered, trait)
			}
		}
		decayed = filtered
	}
	for _, add := range patch.Add {
		text := truncateRunes(strings.TrimSpace(add.Text), 12)
		if text == "" || violatesAnchors(text, origin.AbsoluteAnchors) {
			continue
		}
		weight := add.Weight
		if weight <= 0 || weight > 1 {
			weight = 0.7
		}
		replaced := false
		for i := range decayed {
			if decayed[i].Text == text {
				decayed[i].Weight = weight
				replaced = true
				break
			}
		}
		if !replaced {
			decayed = append(decayed, driftTrait{Text: text, Weight: weight})
		}
	}
	sort.SliceStable(decayed, func(i, j int) bool { return decayed[i].Weight > decayed[j].Weight })
	if len(decayed) > 3 {
		decayed = decayed[:3]
	}
	blob, _ := json.Marshal(decayed)
	if err := db.UpdateAgentEvolvedTraits(accountID, userID, string(blob)); err != nil {
		return err
	}
	if patch.Severity >= 0.6 && strings.TrimSpace(patch.Note) != "" {
		tomorrow := now.AddDate(0, 0, 1).Format("2006-01-02")
		_ = db.InsertZEvents(accountID, userID, []store.ZEvent{{
			Day: tomorrow, Title: truncateRunes(patch.Note, 40), Kind: "mood", Stage: "seed", Weight: 2,
		}})
	}
	log.Printf("[oxyz-nightly] o_drift for %s: %d traits, severity=%.2f", userID, len(decayed), patch.Severity)
	return nil
}

func parseEvolvedTraits(raw string) []driftTrait {
	var traits []driftTrait
	if json.Unmarshal([]byte(raw), &traits) != nil {
		return nil
	}
	return traits
}

func violatesAnchors(text, anchorsJSON string) bool {
	var anchors []string
	_ = json.Unmarshal([]byte(anchorsJSON), &anchors)
	for _, anchor := range anchors {
		if anchor != "" && strings.Contains(text, anchor) {
			return true
		}
	}
	return false
}

// parseJSONObject 容忍代码围栏与多余尾字符：模型偶尔输出 ```json 或额外一个 }。
func parseJSONObject(raw string, out any) error {
	start := strings.Index(raw, "{")
	if start < 0 {
		return fmt.Errorf("没有找到 JSON")
	}
	return json.NewDecoder(strings.NewReader(raw[start:])).Decode(out)
}
