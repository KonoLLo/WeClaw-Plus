package messaging

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"sort"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

const secretUnlockCooldown = 7 * 24 * time.Hour

// saveLifePlan 把同一次 z_plan 输出里的 profile/schedule 落到生活表；
// 失败只记日志，不影响原有 z_plan 的状态与事件。
func saveLifePlan(db *store.DB, accountID int64, userID, day string, plan zPlanOutput, now time.Time) error {
	if db == nil {
		return nil
	}
	lock := lifeLock(accountID, userID)
	lock.Lock()
	defer lock.Unlock()
	existing, hasProfile, _ := db.GetLifeProfile(accountID, userID)
	profile := existing
	if !hasProfile {
		profile = store.LifeProfile{WorldKind: "custom", WealthState: "comfortable", Payday: 5, IncomeLevel: "medium"}
	}
	changed := false
	planCalendar := []lifeHolidayOutput(nil)
	if out := plan.Profile; out != nil {
		if strings.TrimSpace(out.WorldKind) != "" {
			profile.WorldKind = strings.TrimSpace(out.WorldKind)
			changed = true
		}
		if len(out.Roles) > 0 {
			profile.RolesJSON = marshalLifeJSON(out.Roles, profile.RolesJSON)
			changed = true
		}
		if len(out.Resources) > 0 {
			profile.ResourcesJSON = marshalLifeJSON(out.Resources, profile.ResourcesJSON)
			changed = true
		}
		if len(out.Needs) > 0 {
			profile.NeedsJSON = marshalLifeJSON(out.Needs, profile.NeedsJSON)
			changed = true
		}
		planCalendar = normalizeLifeCalendar(out.Calendar)
		if len(planCalendar) > 0 && lifeCalendarEmpty(profile.CalendarJSON) {
			profile.CalendarJSON = marshalLifeJSON(planCalendar, profile.CalendarJSON)
			changed = true
		}
		if strings.TrimSpace(out.RoutineHints) != "" {
			profile.RoutineHints = truncateRunes(strings.TrimSpace(out.RoutineHints), 80)
			changed = true
		}
		if merged := store.MergeLifeHome(profile.HomeJSON, out.Home, day); merged != profile.HomeJSON {
			profile.HomeJSON = merged
			changed = true
		}
		if len(out.Items) > 0 {
			if merged := store.MergeLifeItems(profile.ItemsJSON, out.Items, "own", day); merged != profile.ItemsJSON {
				profile.ItemsJSON = merged
				changed = true
			}
		}
	}
	if profile.WorldKind == "" {
		profile.WorldKind = "custom"
		changed = true
	}
	if profile.WealthState == "" {
		profile.WealthState = "comfortable"
		changed = true
	}
	if profile.Payday < 1 || profile.Payday > 31 {
		profile.Payday = 15
		changed = true
	}
	if profile.IncomeLevel == "" {
		profile.IncomeLevel = "medium"
		changed = true
	}
	if _, err := saveLifeJobPlan(db, accountID, userID, profile, plan, now); err != nil {
		return fmt.Errorf("保存工作失败：%w", err)
	}
	knownWorld := hasProfile || (plan.Profile != nil && strings.TrimSpace(plan.Profile.WorldKind) != "")
	if knownWorld && profile.WorldKind != "modern_human" && lifeCalendarEmpty(profile.CalendarJSON) && len(planCalendar) == 0 {
		_ = db.MarkOXYZJobAt(accountID, userID, "calendar_missing", day, "missing", now)
		if count, err := db.CountOXYZJobsSince(accountID, userID, "calendar_missing", now.AddDate(0, 0, -2)); err == nil && count >= 3 {
			profile.CalendarJSON = lifeCalendarNone
			changed = true
		}
	}
	needs := make(map[string]bool)
	if out := plan.Profile; out != nil {
		for key, allowed := range out.Needs {
			needs[key] = allowed
		}
	}
	if len(needs) == 0 && strings.TrimSpace(profile.NeedsJSON) != "" {
		_ = json.Unmarshal([]byte(profile.NeedsJSON), &needs)
	}
	blocks := ensureLifeEveningCoverage(normalizeLifeSchedule(plan.Schedule, 16, needs),
		fmt.Sprintf("%d:%s:%s", accountID, userID, day), profile)
	if job, ok, _ := db.GetActiveLifeJob(accountID, userID); ok && job.Status == "active" {
		if dayTime, err := time.ParseInLocation("2006-01-02", day, now.Location()); err == nil {
			var missed bool
			blocks, missed = ensureLifeWorkBlock(blocks, job, dayTime)
			if missed {
				_ = db.MarkOXYZJobAt(accountID, userID, store.LifeWorkMissedKind, day, store.LifeWorkMissedSleep, now)
			}
		}
	}
	if len(blocks) > 0 {
		if err := db.ReplaceLifeSchedule(accountID, userID, day, blocks); err != nil {
			return fmt.Errorf("保存日程失败：%w", err)
		}
		changed = true
	}
	oldTies, _ := db.ListLifeSocialTies(accountID, userID)
	ties := mergeLifeSocialTies(oldTies, normalizeLifeSocialTies(plan.SocialTies, now), now)
	if len(ties) > 0 || len(oldTies) > 0 {
		if err := db.ReplaceLifeSocialTies(accountID, userID, ties); err != nil {
			return fmt.Errorf("保存社会关系失败：%w", err)
		}
		changed = true
	}
	// 社交事件的权威源是 life_social_events；这里只把“答应过的具体事”和
	// 模型当天写出的社交小事落进去，不再往 memory_entries 抄一份。
	for _, tie := range plan.SocialTies {
		summary := strings.TrimSpace(tie.Obligation)
		if summary == "" {
			continue
		}
		eventDay := day
		if at := parseLifeObligationAt(tie.ObligationAt, now); !at.IsZero() {
			eventDay = at.In(now.Location()).Format("2006-01-02")
		}
		if _, err := db.RecordLifeSocialEvent(accountID, userID, eventDay, tie.Name, "obligation", summary, "plan", now); err != nil {
			return fmt.Errorf("保存社交事件失败：%w", err)
		}
	}
	for _, event := range plan.SocialEvents {
		if _, err := db.RecordLifeSocialEvent(accountID, userID, day, event.Tie, event.Kind, event.Summary, "plan", now); err != nil {
			return fmt.Errorf("保存社交事件失败：%w", err)
		}
	}
	oldFacts, _ := db.ListLifePrivateFacts(accountID, userID)
	newFacts := normalizeLifePrivateFacts(plan.PrivateFacts)
	if unlockAt := db.SecretUnlockAt(accountID, userID); !unlockAt.IsZero() && now.Sub(unlockAt) < secretUnlockCooldown {
		newFacts = dropNewSecretFacts(newFacts)
	}
	facts := mergeLifePrivateFacts(oldFacts, newFacts, normalizeLifeResolved(plan.PrivateResolved), now)
	if len(facts) > 0 || len(oldFacts) > 0 {
		if err := db.ReplaceLifePrivateFacts(accountID, userID, facts); err != nil {
			return fmt.Errorf("保存隐私事实失败：%w", err)
		}
		changed = true
	}
	if changed {
		return db.SaveLifeProfile(accountID, userID, profile)
	}
	return nil
}

func normalizeLifeSocialTies(items []lifeSocialTieOutput, now time.Time) []store.LifeSocialTie {
	var ties []store.LifeSocialTie
	for _, item := range items {
		name := strings.TrimSpace(item.Name)
		if name == "" {
			continue
		}
		closeness := item.Closeness
		if closeness < 0 {
			closeness = 0
		}
		if closeness > 100 {
			closeness = 100
		}
		ties = append(ties, store.LifeSocialTie{
			Name: name, Role: strings.TrimSpace(item.Role), Closeness: closeness,
			Obligation:   truncateRunes(strings.TrimSpace(item.Obligation), 60),
			ObligationAt: parseLifeObligationAt(item.ObligationAt, now),
			Visibility:   normalizeLifeVisibility(item.Visibility),
		})
		if len(ties) >= 3 {
			break
		}
	}
	return ties
}

func parseLifeObligationAt(raw string, now time.Time) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	for _, layout := range []string{"2006-01-02 15:04", time.RFC3339} {
		if at, err := time.ParseInLocation(layout, raw, now.Location()); err == nil {
			return at
		}
	}
	return time.Time{}
}

func normalizeLifeResolved(items []string) map[string]bool {
	resolved := make(map[string]bool)
	for _, item := range items {
		if text := strings.TrimSpace(item); text != "" {
			resolved[text] = true
		}
	}
	return resolved
}

func lifeCalendarEmpty(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return true
	}
	if raw == lifeCalendarNone {
		return false
	}
	var items []lifeHolidayOutput
	if json.Unmarshal([]byte(raw), &items) != nil {
		return true
	}
	return len(items) == 0
}

func normalizeLifeCalendar(items []lifeHolidayOutput) []lifeHolidayOutput {
	seen := make(map[string]bool)
	var out []lifeHolidayOutput
	for _, item := range items {
		date := strings.TrimSpace(item.Date)
		name := truncateRunes(strings.TrimSpace(item.Name), 20)
		if date == "" || name == "" || seen[date] {
			continue
		}
		parsed, err := time.Parse("01-02", date)
		if err != nil || parsed.Format("01-02") != date {
			continue
		}
		seen[date] = true
		out = append(out, lifeHolidayOutput{Date: date, Name: name})
		if len(out) >= 3 {
			break
		}
	}
	return out
}

func normalizeLifePrivateFacts(items []lifePrivateFactOutput) []store.LifePrivateFact {
	var facts []store.LifePrivateFact
	for _, item := range items {
		text := strings.TrimSpace(item.Text)
		if text == "" {
			continue
		}
		facts = append(facts, store.LifePrivateFact{
			Text: truncateRunes(text, 80), Visibility: normalizeLifeVisibility(item.Visibility),
		})
		if len(facts) >= 5 {
			break
		}
	}
	return facts
}

func normalizeLifeVisibility(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "public", "familiar", "close", "secret":
		return strings.ToLower(strings.TrimSpace(value))
	default:
		return "public"
	}
}

func marshalLifeJSON(value any, fallback string) string {
	raw, err := json.Marshal(value)
	if err != nil || len(raw) == 0 {
		return fallback
	}
	return string(raw)
}

// normalizeLifeSchedule 只做结构与时间校验：不假设 kind 语义，跨午夜自动拆分，
// 重叠/非法时间直接丢弃，最多 max 块。
func normalizeLifeSchedule(items []lifeBlockOutput, max int, needs map[string]bool) []store.LifeBlock {
	if max <= 0 {
		max = 16
	}
	var blocks []store.LifeBlock
	for _, item := range items {
		if item.Need != "" && needs != nil {
			if allowed, ok := needs[item.Need]; ok && !allowed {
				continue
			}
		}
		start, err := parseLifeClock(item.Start)
		if err != nil {
			continue
		}
		end, err := parseLifeClock(item.End)
		if err != nil || start == end {
			continue
		}
		title := strings.TrimSpace(item.Title)
		if title == "" {
			title = strings.TrimSpace(item.Kind)
		}
		if title == "" {
			continue
		}
		cost := item.EnergyCost
		if cost < -20 {
			cost = -20
		}
		if cost > 40 {
			cost = 40
		}
		if end < start {
			// 23:00–01:00：拆成当天尾段与次日凌晨段。
			blocks = append(blocks, store.LifeBlock{
				StartMin: start, EndMin: 24 * 60, Kind: item.Kind, Need: item.Need, Title: title,
				Location: item.Location, EnergyCost: cost, Visibility: "public",
			})
			if end > 0 {
				blocks = append(blocks, store.LifeBlock{
					StartMin: 0, EndMin: end, Kind: item.Kind, Need: item.Need, Title: title,
					Location: item.Location, EnergyCost: cost, Visibility: "public",
				})
			}
			continue
		}
		blocks = append(blocks, store.LifeBlock{
			StartMin: start, EndMin: end, Kind: item.Kind, Need: item.Need, Title: title,
			Location: item.Location, EnergyCost: cost, Visibility: "public",
		})
	}
	sort.SliceStable(blocks, func(i, j int) bool { return blocks[i].StartMin < blocks[j].StartMin })
	var out []store.LifeBlock
	lastEnd := -1
	for _, block := range blocks {
		if block.StartMin < lastEnd {
			continue
		}
		block.BlockID = len(out) + 1
		out = append(out, block)
		lastEnd = block.EndMin
		if len(out) >= max {
			break
		}
	}
	return out
}

const lifeEveningStartMin = 18 * 60

// ensureLifeEveningCoverage fills uncovered time after 18:00 with a neutral
// evening block. Models frequently stop the schedule at the end of work,
// which made the snapshot fall back to a stale "在家" after 18:00.
func ensureLifeEveningCoverage(blocks []store.LifeBlock, seed string, profile store.LifeProfile) []store.LifeBlock {
	if len(blocks) == 0 {
		return blocks
	}
	sorted := append([]store.LifeBlock(nil), blocks...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].StartMin < sorted[j].StartMin })
	out := make([]store.LifeBlock, 0, len(sorted)+2)
	cursor := lifeEveningStartMin
	addFree := func(start, end int) {
		if start >= end {
			return
		}
		out = append(out, store.LifeBlock{
			StartMin: start, EndMin: end, Kind: "life",
			Title: eveningFallbackTitle(seed, start, profile), Visibility: "public",
		})
	}
	for _, block := range sorted {
		if block.EndMin <= lifeEveningStartMin {
			out = append(out, block)
			continue
		}
		if block.StartMin > cursor {
			addFree(cursor, block.StartMin)
		}
		out = append(out, block)
		if block.EndMin > cursor {
			cursor = block.EndMin
		}
	}
	addFree(cursor, 24*60)
	for i := range out {
		out[i].BlockID = i + 1
	}
	return out
}

func eveningFallbackTitles(profile store.LifeProfile) []string {
	if strings.EqualFold(strings.TrimSpace(profile.WorldKind), "modern_human") {
		return []string{"自由活动", "吃晚饭", "洗漱", "看剧", "散步", "收拾房间"}
	}
	return []string{"自由活动", "休息", "收拾东西", "发会儿呆"}
}

// eveningFallbackTitle 用账号/用户/日期/时间段做稳定散列：
// 同一天同一段不闪烁，不同日期又能换词，避免每晚都是“自由活动”。
func eveningFallbackTitle(seed string, startMin int, profile store.LifeProfile) string {
	pool := eveningFallbackTitles(profile)
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(fmt.Sprintf("%s:%d", seed, startMin)))
	return pool[int(hash.Sum32())%len(pool)]
}

func parseLifeClock(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	parts := strings.Split(raw, ":")
	if len(parts) != 2 {
		return 0, fmt.Errorf("时间格式错误：%s", raw)
	}
	hour, err := atoiLife(parts[0])
	if err != nil || hour < 0 || hour > 24 {
		return 0, fmt.Errorf("小时错误：%s", raw)
	}
	minute, err := atoiLife(parts[1])
	if err != nil || minute < 0 || minute > 59 {
		return 0, fmt.Errorf("分钟错误：%s", raw)
	}
	if hour == 24 && minute != 0 {
		return 0, fmt.Errorf("24 点只能写 24:00")
	}
	return hour*60 + minute, nil
}

func atoiLife(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, fmt.Errorf("空数字")
	}
	n := 0
	for _, r := range raw {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("不是数字：%s", raw)
		}
		n = n*10 + int(r-'0')
		if n > 100000 {
			return 0, fmt.Errorf("数字过大")
		}
	}
	return n, nil
}

// mergeLifeSocialTies 保留 7 天内模型漏掉的旧关系，避免一晚抽风就“失忆”；
// 新关系覆盖同名旧关系，最多保留 3 个。
func mergeLifeSocialTies(oldTies, newTies []store.LifeSocialTie, now time.Time) []store.LifeSocialTie {
	seen := make(map[string]bool)
	var out []store.LifeSocialTie
	for _, tie := range newTies {
		key := strings.ToLower(strings.TrimSpace(tie.Name))
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		tie.UpdatedAt = now
		out = append(out, tie)
	}
	for _, tie := range oldTies {
		key := strings.ToLower(strings.TrimSpace(tie.Name))
		if key == "" || seen[key] {
			continue
		}
		if now.Sub(tie.UpdatedAt) <= 7*24*time.Hour {
			out = append(out, tie)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	if len(out) > 3 {
		out = out[:3]
	}
	return out
}

// dropNewSecretFacts 在刚解锁心事的冷却期内直接丢弃模型新造的 secret；
// 旧的 secret 由 mergeLifePrivateFacts 从 oldFacts 保留，不在这里删。
func dropNewSecretFacts(facts []store.LifePrivateFact) []store.LifePrivateFact {
	out := facts[:0]
	for _, fact := range facts {
		if fact.Visibility == "secret" {
			continue
		}
		out = append(out, fact)
	}
	return out
}

// mergeLifePrivateFacts 保留 7 天内模型漏掉的旧心事；secret 同时最多 1 条，
// 旧 secret 优先，避免模型每晚不断造新秘密。
func mergeLifePrivateFacts(oldFacts, newFacts []store.LifePrivateFact, resolved map[string]bool, now time.Time) []store.LifePrivateFact {
	oldByText := make(map[string]store.LifePrivateFact, len(oldFacts))
	oldSecret := false
	for _, fact := range oldFacts {
		key := strings.TrimSpace(fact.Text)
		if key != "" && !resolved[key] {
			oldByText[key] = fact
			if fact.Visibility == "secret" && !lifeFactExpired(fact.ExpiresDay, now) &&
				now.Sub(fact.CreatedAt) <= 7*24*time.Hour {
				oldSecret = true
			}
		}
	}
	seen := make(map[string]bool)
	secretCount := 0
	var out []store.LifePrivateFact
	add := func(fact store.LifePrivateFact) {
		key := strings.TrimSpace(fact.Text)
		if key == "" || seen[key] || lifeFactExpired(fact.ExpiresDay, now) {
			return
		}
		if fact.Visibility == "secret" {
			if secretCount > 0 || (oldSecret && oldByText[key].Text == "") {
				return
			}
			secretCount++
		}
		seen[key] = true
		out = append(out, fact)
	}
	for _, fact := range newFacts {
		if resolved[strings.TrimSpace(fact.Text)] {
			continue
		}
		if old, ok := oldByText[strings.TrimSpace(fact.Text)]; ok {
			fact.CreatedAt = old.CreatedAt
			// 已解锁的心事不能被模型下一晚重新标回 secret。
			if old.Visibility != "secret" && fact.Visibility == "secret" {
				fact.Visibility = old.Visibility
			}
		} else if fact.CreatedAt.IsZero() {
			fact.CreatedAt = now
		}
		// 旧 secret 已存在时，不接受新的 secret 文本。
		if fact.Visibility == "secret" && oldSecret {
			continue
		}
		add(fact)
	}
	for _, fact := range oldFacts {
		if resolved[strings.TrimSpace(fact.Text)] {
			continue
		}
		if now.Sub(fact.CreatedAt) <= 7*24*time.Hour {
			add(fact)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if len(out) > 5 {
		out = out[:5]
	}
	return out
}

func lifeFactExpired(expiresDay string, now time.Time) bool {
	expiresDay = strings.TrimSpace(expiresDay)
	if expiresDay == "" {
		return false
	}
	day, err := time.ParseInLocation("2006-01-02", expiresDay, now.Location())
	if err != nil {
		return false
	}
	return now.After(day.AddDate(0, 0, 1))
}
