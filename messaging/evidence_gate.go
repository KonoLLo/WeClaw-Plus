package messaging

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// 回忆触发器：时间锚点要广，排除条件要准。命中的问题必须先用 recall_chat
// 查证；模型未查证却给出具体细节时，由系统在发送前拦截一次并重写。

var recallTimeAnchors = []string{
	"上次", "上回", "那天", "那次", "当时", "之前", "以前", "曾经",
	"去年", "前年", "上周", "上个月", "上上个月", "昨天", "前天", "有一回", "有一年",
	"约好", "答应过", "说过", "提过", "记得", "你还记得", "记不记得", "有没有说过",
	"我跟你说过", "你跟我说过",
}

var recallActionWords = []string{
	"去", "来", "说", "聊", "讲", "吃", "喝", "玩", "看", "买", "做", "提", "推荐", "告诉", "约",
}

// Strong anchors are enough on their own; weak ones (之前/以前/去年…) need an
// action word so ordinary statements like “以前我不这样” do not trigger.
var recallStrongAnchors = []string{
	"上次", "上回", "那天", "那次", "有一回", "约好", "答应过", "说过", "提过",
	"记得", "你还记得", "记不记得", "有没有说过", "我跟你说过", "你跟我说过",
}

var recallFutureMarkers = []string{"下次", "改天", "以后", "将来", "明天", "下个月", "下周"}
var recallPresentMarkers = []string{"刚才", "刚刚", "这会儿", "现在"}

func isRecallQuery(text string) bool {
	t := strings.TrimSpace(text)
	if utf8.RuneCountInString(t) < 4 {
		return false
	}
	if strings.HasPrefix(t, "/") || strings.HasPrefix(t, "@") {
		return false
	}
	// 当前会话里的“刚才”由上下文承担，不查档案库。
	if containsAny(t, recallPresentMarkers) {
		return false
	}
	if containsAny(t, recallTimeAnchors) {
		if containsAny(t, recallStrongAnchors) {
			return true
		}
		return containsAny(t, recallActionWords)
	}
	return false
}

func containsAny(text string, words []string) bool {
	for _, word := range words {
		if strings.Contains(text, word) {
			return true
		}
	}
	return false
}

var (
	quotedDetailPattern = regexp.MustCompile(`[“"「『][^”"」』]{2,}[”"」』]`)
	dateDetailPattern   = regexp.MustCompile(`\d{1,2}\s*月\s*\d{1,2}\s*[日号]|\d{4}\s*年|\d{1,2}\s*点|\d{1,2}:\d{2}`)
	placeDetailPattern  = regexp.MustCompile(`[\p{Han}A-Za-z0-9]{2,}(店|路|街|公园|餐厅|广场|小区|大厦|酒店)`)
	timeWordPattern     = regexp.MustCompile(`上周[一二三四五六日天]|上个月|去年|前天|昨天|那天|当时`)
	quantityPattern     = regexp.MustCompile(`\d+\s*(块|元|次|岁|斤|公里|杯|碗|个)`)
)

// hasConcreteDetail reports whether a reply contains details a fabrication
// would need: quotes, dates, places, quantities or explicit past-time words.
func hasConcreteDetail(reply string) bool {
	if utf8.RuneCountInString(reply) < 8 {
		return false
	}
	return quotedDetailPattern.MatchString(reply) ||
		dateDetailPattern.MatchString(reply) ||
		placeDetailPattern.MatchString(reply) ||
		timeWordPattern.MatchString(reply) ||
		quantityPattern.MatchString(reply)
}

func evidenceForgottenLine() string {
	return "唔，这段我真想不起来了，你提醒我一下？"
}

// SetEvidenceGate toggles the recall evidence gate at runtime.
func (h *Handler) SetEvidenceGate(enabled bool) { h.evidenceGate.Store(enabled) }

// EvidenceGateEnabled reports whether unverified recall replies are rewritten.
func (h *Handler) EvidenceGateEnabled() bool { return h.evidenceGate.Load() }
