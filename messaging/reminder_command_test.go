package messaging

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
)

func testReminderNow() time.Time {
	return time.Date(2026, 11, 26, 10, 0, 0, 0, time.Local)
}

func TestParseReminderOneShot(t *testing.T) {
	now := testReminderNow()
	cases := []struct {
		text        string
		wantContent string
		wantAt      string
	}{
		{"提醒我明天上午9点交报告", "交报告", "2026-11-27T09:00:00"},
		{"明天9点提醒我交报告", "交报告", "2026-11-27T09:00:00"},
		{"30分钟后提醒我喝水", "喝水", "2026-11-26T10:30:00"},
		{"半小时后提醒我关火", "关火", "2026-11-26T10:30:00"},
		{"一个半小时后提醒我取快递", "取快递", "2026-11-26T11:30:00"},
		{"3天后提醒我交报告", "交报告", "2026-11-29T10:00:00"},
		{"2周后提醒我复查", "复查", "2026-12-10T10:00:00"},
		{"十五分钟后提醒我喝水", "喝水", "2026-11-26T10:15:00"},
		{"提醒我十分钟后喝水", "喝水", "2026-11-26T10:10:00"},
		{"提醒我1小时后喝水", "喝水", "2026-11-26T11:00:00"},
		{"提醒我两小时后喝水", "喝水", "2026-11-26T12:00:00"},
		{"提醒我9点喝水", "喝水", "2026-11-27T09:00:00"},
		{"提醒我10点半开会", "开会", "2026-11-26T10:30:00"},
		{"提醒我晚上12点睡觉", "睡觉", "2026-11-27T00:00:00"},
		{"帮我提醒我明天9点交报告", "交报告", "2026-11-27T09:00:00"},
		{"设个提醒：30分钟后喝水", "喝水", "2026-11-26T10:30:00"},
		{"明天早上7点叫我起床", "起床", "2026-11-27T07:00:00"},
		{"明早7点叫我起床", "起床", "2026-11-27T07:00:00"},
		{"今晚8点叫我吃饭", "吃饭", "2026-11-26T20:00:00"},
		{"明晚8点提醒我开会", "开会", "2026-11-27T20:00:00"},
		{"提醒我明天9点钟交报告", "交报告", "2026-11-27T09:00:00"},
		{"提醒我明天9点请客", "请客", "2026-11-27T09:00:00"},
		{"提醒我明天9点一下雨就收衣服", "一下雨就收衣服", "2026-11-27T09:00:00"},
		{"提醒我明天9点给我妈打电话", "给我妈打电话", "2026-11-27T09:00:00"},
		{"提醒我明天9点记得带伞", "记得带伞", "2026-11-27T09:00:00"},
		{"提醒下我30分钟后喝水", "喝水", "2026-11-26T10:30:00"},
		{"一分钟后用一句话提醒我喝水", "喝水", "2026-11-26T10:01:00"},
		{"明天9点用聊天的语气提醒我交报告", "交报告", "2026-11-27T09:00:00"},
		{"简短提醒我30分钟后喝水", "喝水", "2026-11-26T10:30:00"},
		{"明天9点提醒我用一句话总结文章", "用一句话总结文章", "2026-11-27T09:00:00"},
	}
	for _, tc := range cases {
		req, ok := parseReminderRequestAt(tc.text, now)
		if !ok {
			t.Fatalf("%q was not recognized as a reminder", tc.text)
		}
		if req.Err != "" {
			t.Fatalf("%q returned error: %s", tc.text, req.Err)
		}
		if req.Content != tc.wantContent {
			t.Errorf("%q content = %q, want %q", tc.text, req.Content, tc.wantContent)
		}
		if want := "at:" + tc.wantAt; req.Schedule != want {
			t.Errorf("%q schedule = %q, want %q", tc.text, req.Schedule, want)
		}
		if !req.Next.Equal(time.Date(
			req.Next.Year(), req.Next.Month(), req.Next.Day(),
			req.Next.Hour(), req.Next.Minute(), req.Next.Second(), 0, req.Next.Location())) {
			t.Errorf("%q Next has sub-second precision: %v", tc.text, req.Next)
		}
	}
}

type stubReminderAgent struct {
	reply          string
	err            error
	conversationID string
	prompt         string
}

func (a *stubReminderAgent) Chat(_ context.Context, conversationID, message string) (string, error) {
	a.conversationID = conversationID
	a.prompt = message
	return a.reply, a.err
}

func (a *stubReminderAgent) ResetSession(context.Context, string) (string, error) {
	return "", nil
}

func (a *stubReminderAgent) Info() agent.AgentInfo { return agent.AgentInfo{} }

func (a *stubReminderAgent) SetCwd(string) {}

func TestReminderMessageUsesChatAgent(t *testing.T) {
	ag := &stubReminderAgent{reply: "该喝水啦，忙完记得补口水。"}
	s := NewCronScheduler(nil, nil, "", func(string) agent.Agent { return ag })

	got, err := s.reminderMessage(context.Background(), CronJob{ID: "r1", Message: "喝水"}, "u1", "喝水", s.getAgent)
	if err != nil || got != ag.reply {
		t.Fatalf("reminderMessage() = %q, %v, want agent reply %q", got, err, ag.reply)
	}
	if ag.conversationID != "u1" {
		t.Errorf("agent conversation = %q, want u1", ag.conversationID)
	}
	if !strings.Contains(ag.prompt, "喝水") || !strings.Contains(ag.prompt, "聊天") {
		t.Errorf("agent prompt does not carry chat-style reminder context: %q", ag.prompt)
	}
}

func TestReminderMessageUsesOriginalTextWhenModelFails(t *testing.T) {
	ag := &stubReminderAgent{err: errors.New("offline")}
	s := NewCronScheduler(nil, nil, "", func(string) agent.Agent { return ag })

	if got, err := s.reminderMessage(context.Background(), CronJob{ID: "r1", Message: "喝水"}, "u1", "喝水", s.getAgent); err != nil || got != "喝水" {
		t.Fatalf("reminderMessage() = %q, %v, want original reminder", got, err)
	}
}

func TestParseReminderShorthandTomorrowAtSixAM(t *testing.T) {
	now := time.Date(2026, 11, 26, 6, 0, 0, 0, time.Local)
	req, ok := parseReminderRequestAt("明早7点叫我起床", now)
	if !ok || req.Err != "" {
		t.Fatalf("明早7点 failed: ok=%v err=%q", ok, req.Err)
	}
	if req.Content != "起床" || req.Schedule != "at:2026-11-27T07:00:00" {
		t.Fatalf("明早7点 parsed as content=%q schedule=%q", req.Content, req.Schedule)
	}
}

func TestParseReminderRepeating(t *testing.T) {
	now := testReminderNow()
	cases := []struct {
		text        string
		wantContent string
		wantCron    string
		wantNext    string
	}{
		{"每天下午5点提醒我写日报", "写日报", "0 17 * * *", "2026-11-26T17:00:00"},
		{"提醒我每天下午5点写日报", "写日报", "0 17 * * *", "2026-11-26T17:00:00"},
		{"每周一上午10点提醒我开会", "开会", "0 10 * * 1", "2026-11-30T10:00:00"},
		{"每个工作日下午6点提醒我下班", "下班", "0 18 * * 1-5", "2026-11-26T18:00:00"},
	}
	for _, tc := range cases {
		req, ok := parseReminderRequestAt(tc.text, now)
		if !ok {
			t.Fatalf("%q was not recognized as a reminder", tc.text)
		}
		if req.Err != "" {
			t.Fatalf("%q returned error: %s", tc.text, req.Err)
		}
		if req.Content != tc.wantContent {
			t.Errorf("%q content = %q, want %q", tc.text, req.Content, tc.wantContent)
		}
		if req.Schedule != tc.wantCron {
			t.Errorf("%q schedule = %q, want %q", tc.text, req.Schedule, tc.wantCron)
		}
		want, err := time.ParseInLocation("2006-01-02T15:04:05", tc.wantNext, time.Local)
		if err != nil {
			t.Fatal(err)
		}
		if !req.Next.Equal(want) {
			t.Errorf("%q next = %v, want %v", tc.text, req.Next, want)
		}
	}
}

func TestParseReminderRejectsBadInput(t *testing.T) {
	now := testReminderNow()
	for _, tc := range []struct {
		text    string
		wantErr string
	}{
		{"提醒我今天上午9点喝水", "已经过了"},
		{"提醒我今早8点喝水", "已经过了"},
		{"提醒我明天上午9点", "做什么"},
		{"提醒我25点喝水", "钟点"},
		{"提醒我下周一下午3点开会", "还没支持"},
		{"提醒我周五下午3点开会", "还没支持"},
		{"提醒我明天9点开会讨论10点方案", "只定一个时间"},
		{"提醒我每天下午5点", "做什么"},
		{"提醒我30分钟后9点喝水", "只认一个时间"},
		{"提醒我每天30分钟后喝水", "不能再加"},
		{"提醒我明晚12点睡觉", "晚上12点"},
		{"提醒我明天晚上12点睡觉", "晚上12点"},
	} {
		req, ok := parseReminderRequestAt(tc.text, now)
		if !ok {
			t.Fatalf("%q should be recognized as reminder intent", tc.text)
		}
		if req.Err == "" || !strings.Contains(req.Err, tc.wantErr) {
			t.Errorf("%q error = %q, want containing %q", tc.text, req.Err, tc.wantErr)
		}
	}
}

func TestParseReminderIntentGuard(t *testing.T) {
	now := testReminderNow()
	if _, ok := parseReminderRequestAt("这个提醒功能明天上线", now); ok {
		t.Fatal("ordinary mention of 提醒 was claimed as a reminder")
	}
	if _, ok := parseReminderRequestAt("提醒我们明天9点开会", now); ok {
		t.Fatal("提醒我们 should not be treated as 提醒我")
	}
	// “叫我/喊我”只有带时间线索才算提醒，否则是闲聊（回归：女仆那类角色扮演被误判）。
	for _, text := range []string{
		"你叫我主人吗，看来你想当我的小女仆",
		"以后叫我姐姐",
		"你喊我一声试试",
	} {
		if _, ok := parseReminderRequestAt(text, now); ok {
			t.Fatalf("%q must not be claimed as a reminder", text)
		}
	}
	// 带时间线索的“叫我”仍然有效。
	if req, ok := parseReminderRequestAt("明天早上7点叫我起床", now); !ok || req.Content != "起床" {
		t.Fatalf("timed 叫我 should stay a reminder: ok=%v req=%+v", ok, req)
	}
}

func TestDirectReminderWithoutTargetRecordsFailure(t *testing.T) {
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	job := CronJob{
		ID:       "rm1",
		Name:     "提醒：喝水",
		Enabled:  true,
		Schedule: "every:1h",
		Message:  "喝水",
		UserID:   "u",
		Direct:   true,
		State:    JobState{NextRunAt: time.Now().Add(-time.Minute)},
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	s := NewCronScheduler(store, nil, "", nil)
	s.executeJob(context.Background(), job)

	got, ok := store.Get("rm1")
	if !ok {
		t.Fatal("job disappeared")
	}
	if got.State.RunCount != 1 || got.State.LastStatus != "error" {
		t.Fatalf("direct reminder did not record its no-target failure: %+v", got.State)
	}
}

func TestParseReminderChineseNumbers(t *testing.T) {
	cases := map[string]int{
		"一": 1, "两": 2, "十": 10, "十五": 15, "二十": 20, "二十三": 23, "零": 0,
	}
	for raw, want := range cases {
		got, ok := parseReminderNumber(raw)
		if !ok || got != want {
			t.Errorf("parseReminderNumber(%q) = %d, %v; want %d, true", raw, got, ok, want)
		}
	}
	for _, raw := range []string{"", "一百", "abc"} {
		if _, ok := parseReminderNumber(raw); ok {
			t.Errorf("parseReminderNumber(%q) unexpectedly succeeded", raw)
		}
	}
}

func TestSlashReminderArg(t *testing.T) {
	if arg, ok := slashReminderArg("/提醒 明天9点 交报告"); !ok || arg != "明天9点 交报告" {
		t.Fatalf("arg = %q ok=%v", arg, ok)
	}
	if arg, ok := slashReminderArg("/remind 30分钟后 喝水"); !ok || arg != "30分钟后 喝水" {
		t.Fatalf("arg = %q ok=%v", arg, ok)
	}
	if arg, ok := slashReminderArg("/提醒"); !ok || arg != "" {
		t.Fatalf("bare command = %q ok=%v", arg, ok)
	}
	if _, ok := slashReminderArg("提醒我明天9点交报告"); ok {
		t.Fatal("natural wording must not trigger the reminder command")
	}
}

func TestReminderSlashTextReusesParser(t *testing.T) {
	now := testReminderNow()
	req, ok := parseReminderRequestAt(reminderSlashText("明天9点 交报告"), now)
	if !ok || req.Err != "" || req.Content != "交报告" {
		t.Fatalf("slash reminder parse = %+v ok=%v", req, ok)
	}
	req, ok = parseReminderRequestAt(reminderSlashText("每天下午5点写日报"), now)
	if !ok || req.Err != "" || req.Schedule != "0 17 * * *" {
		t.Fatalf("slash repeat parse = %+v ok=%v", req, ok)
	}
}

// ---------- P1-26：自然语提醒接现成解析器（有时间才接管） ----------

func newReminderHandler(t *testing.T) *Handler {
	t.Helper()
	store := NewCronStore(filepath.Join(t.TempDir(), "jobs.json"))
	h := NewHandler(nil, nil)
	h.SetAccountID(7)
	h.SetAllowedUsers([]string{"user"})
	h.SetCronStore(store)
	return h
}

func reminderUserMessage(text string) ilink.WeixinMessage {
	return ilink.WeixinMessage{FromUserID: "user", ContextToken: "ctx",
		ItemList: []ilink.MessageItem{{Type: ilink.ItemTypeText, TextItem: &ilink.TextItem{Text: text}}}}
}

func TestP126NaturalLanguageCreatesReminder(t *testing.T) {
	h := newReminderHandler(t)
	client, probe := newOutboundClient(t)

	if ok := h.handleReminderRequest(context.Background(), client, reminderUserMessage("2分钟后提醒我喝水"), "2分钟后提醒我喝水", ""); !ok {
		t.Fatal("带时间的自然语提醒没有被接管")
	}
	jobs := h.cronStore.List()
	if len(jobs) != 1 {
		t.Fatalf("自然语提醒落库条数 = %d，want 1", len(jobs))
	}
	if jobs[0].Message != "喝水" || !jobs[0].Direct || !jobs[0].State.DeleteAfter {
		t.Fatalf("自然语提醒落库字段不对：%+v", jobs[0])
	}
	if texts := probe.snapshot(); len(texts) != 1 || !strings.Contains(texts[0], "内容：喝水") {
		t.Fatalf("自然语提醒回执 = %v", texts)
	}
}

func TestP126NaturalLanguageWithoutTimeIsSilent(t *testing.T) {
	h := newReminderHandler(t)
	client, probe := newOutboundClient(t)

	if ok := h.handleReminderRequest(context.Background(), client, reminderUserMessage("你提醒我一下什么叫成长"), "你提醒我一下什么叫成长", ""); ok {
		t.Fatal("没有时间表达的自然语被误当提醒接管")
	}
	if jobs := h.cronStore.List(); len(jobs) != 0 {
		t.Fatalf("没有时间的自然语不应建 job：%+v", jobs)
	}
	if texts := probe.snapshot(); len(texts) != 0 {
		t.Fatalf("没有时间的自然语不应回任何提示：%v", texts)
	}
}

func TestP126NaturalLanguageTomorrowReminder(t *testing.T) {
	h := newReminderHandler(t)
	client, _ := newOutboundClient(t)

	if ok := h.handleReminderRequest(context.Background(), client, reminderUserMessage("记得提醒我明天9点交报告"), "记得提醒我明天9点交报告", ""); !ok {
		t.Fatal("“记得提醒我明天9点交报告”没有被接管")
	}
	jobs := h.cronStore.List()
	if len(jobs) != 1 || jobs[0].Message != "交报告" || !jobs[0].State.DeleteAfter {
		t.Fatalf("自然语明天提醒落库不对：%+v", jobs)
	}
}

func TestP126SlashReminderPathUnchanged(t *testing.T) {
	h := newReminderHandler(t)
	client, probe := newOutboundClient(t)

	if ok := h.handleReminderRequest(context.Background(), client, reminderUserMessage("/提醒 明天9点 交报告"), "/提醒 明天9点 交报告", ""); !ok {
		t.Fatal("/提醒 原路径没有被接管")
	}
	jobs := h.cronStore.List()
	if len(jobs) != 1 || jobs[0].Message != "交报告" || !jobs[0].State.DeleteAfter {
		t.Fatalf("/提醒 落库不对：%+v", jobs)
	}
	if texts := probe.snapshot(); len(texts) != 1 || !strings.Contains(texts[0], "好，定好了") {
		t.Fatalf("/提醒 回执变了：%v", texts)
	}
}
