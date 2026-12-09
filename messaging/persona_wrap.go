package messaging

import (
	"context"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/fastclaw-ai/weclaw/agent"
	"github.com/fastclaw-ai/weclaw/ilink"
)

const (
	personaWrapTimeout  = 15 * time.Second
	personaWrapMaxRunes = 120
)

// personaChatter is the one-off, history-free persona call exposed by HTTP
// agents. ACP/CLI agents do not implement it, so their replies stay unwrapped.
// conversationID 必填（P0-11b）：身份按会话 scope 取，传空会降级成静态兜底。
type personaChatter interface {
	ChatWithPersona(ctx context.Context, conversationID, message string) (string, error)
}

// personaWrap keeps a system-generated body (terminal output, receipt, notice)
// verbatim and asks the model for a short in-character opener and closer.
// Any failure returns the body unchanged so facts always reach the user.
func (h *Handler) personaWrap(ctx context.Context, rawUserID, body string) string {
	body = strings.TrimSpace(body)
	if body == "" || h == nil {
		return body
	}
	ag := h.getDefaultAgent()
	if ag == nil {
		return body
	}
	chatter, ok := ag.(personaChatter)
	if !ok {
		return body
	}
	wctx, cancel := context.WithTimeout(ctx, personaWrapTimeout)
	defer cancel()
	out, err := chatter.ChatWithPersona(wctx, h.dataUser(rawUserID), buildPersonaWrapPrompt(body))
	if err != nil {
		log.Printf("[persona] wrap call failed: %v", err)
		return body
	}
	opener, closer := splitPersonaWrap(out)
	if opener == "" && closer == "" {
		return body
	}
	parts := make([]string, 0, 3)
	if opener != "" {
		parts = append(parts, opener)
	}
	parts = append(parts, body)
	if closer != "" {
		parts = append(parts, closer)
	}
	return strings.Join(parts, "\n\n")
}

func buildPersonaWrapPrompt(body string) string {
	preview := []rune(body)
	if len(preview) > 1500 {
		preview = append(preview[:1500], []rune("…")...)
	}
	return "下面是一段系统正文（终端输出、文件回执或系统提示），用户会在正文前后看到你写的两句话。\n" +
		"请以你当前的人格写一句开场白和一句收尾白，要求：\n" +
		"- 各不超过 50 字，口语化，符合你的人格；\n" +
		"- 绝对不要复述、改写、总结正文；\n" +
		"- 不要重复正文里已有的建议或引导语（例如“接下来直接说要查什么”）；\n" +
		"- 收尾只表达你的态度、情绪或一句自然回应；\n" +
		"- 只输出两段文字，中间用单独一行 === 分隔。\n\n" +
		"正文：\n" + string(preview)
}

func splitPersonaWrap(out string) (string, string) {
	out = strings.TrimSpace(out)
	if out == "" {
		return "", ""
	}
	parts := strings.SplitN(out, "===", 2)
	opener := cleanPersonaWrapLine(parts[0])
	closer := ""
	if len(parts) == 2 {
		closer = cleanPersonaWrapLine(parts[1])
	}
	if opener == "===" {
		opener = ""
	}
	return opener, closer
}

func cleanPersonaWrapLine(line string) string {
	line = strings.TrimSpace(line)
	line = strings.Trim(line, "`")
	for _, prefix := range []string{"开场白：", "开场白:", "开场：", "开场:", "收尾白：", "收尾白:", "收尾：", "收尾:", "结尾：", "结尾:"} {
		line = strings.TrimPrefix(line, prefix)
	}
	line = strings.TrimSpace(line)
	if utf8.RuneCountInString(line) > personaWrapMaxRunes {
		line = string([]rune(line)[:personaWrapMaxRunes])
	}
	return line
}

// friendlyAgentError maps provider failures to a short human notice. The full
// error stays in the log; users should not have to read raw provider JSON.
//
// 判据来自 classifyAgentError（再往上是 agent.ClassifyAgentError），**不再按错误文本
// contains 猜状态码** —— 旧的 `strings.Contains(msg, "503")` 会把「body 里恰好带 503
// 字样的 4xx 错误」误判成上游故障（批 13 N13-10）。
func friendlyAgentError(err error) string {
	if err == nil {
		return ""
	}
	_, kind := classifyAgentError(err)
	switch kind {
	case agent.AgentErrorRateLimit:
		return "模型这会儿被限流了，缓半分钟再试一次？"
	case agent.AgentErrorTimeout:
		return "这轮等太久了，我先停下了；稍后重试，或者换个模型试试？"
	case agent.AgentErrorAuth:
		return "模型鉴权没过，管理员检查一下服务商 Key 吧。"
	case agent.AgentErrorServer:
		return "模型服务这会儿不太稳定，稍后再试一次？"
	case agent.AgentErrorContextLength:
		return "这轮上下文太长了，用 /new 开个新会话再试？"
	default:
		return "这轮没跑通，错误已经记到日志里了；要不要再试一次？"
	}
}

// classifyAgentError 是 agent.ClassifyAgentError 的薄封装（批 13 · A13）。
// 本包不得再写第二份判据；friendlyAgentError 与 agentErrorReply 都经这里。
func classifyAgentError(err error) (retryable bool, notice string) {
	return agent.ClassifyAgentError(err)
}

// 8 个真人回合出串点的可区分标识（批 13 硬前置：总把关 20:11 升硬）。
// 没有标识的话，「这句是从哪条路发出去的」在日志里永远答不出。
const (
	agentErrorPointMergedBatch     = "merged_batch"
	agentErrorPointDefaultAgent    = "default_agent"
	agentErrorPointNamedAgent      = "named_agent"
	agentErrorPointBroadcastLookup = "broadcast_agent_lookup"
	agentErrorPointBroadcastChat   = "broadcast_chat"
	agentErrorPointImage           = "image"
	agentErrorPointVideoNative     = "video_native"
	agentErrorPointVideoKeyframes  = "video_keyframes"
)

// agentErrorPoints 是出串点取值表；assertAgentErrorPoint 按它校验（A13）。
var agentErrorPoints = []string{
	agentErrorPointMergedBatch,
	agentErrorPointDefaultAgent,
	agentErrorPointNamedAgent,
	agentErrorPointBroadcastLookup,
	agentErrorPointBroadcastChat,
	agentErrorPointImage,
	agentErrorPointVideoNative,
	agentErrorPointVideoKeyframes,
}

// assertAgentErrorPoint 让「点号漏传 / 传错」在**构造期**就炸，而不是运行期静默
// （A16 恒哑巴装配的①）。生产 8 个调用点全用常量，恒不触发。
func assertAgentErrorPoint(point string) {
	for _, candidate := range agentErrorPoints {
		if candidate == point {
			return
		}
	}
	panic("agent-error: 未知出串点 " + point + "（不在取值表内）")
}

// agentRetryQueueText 是「模型暂时不可用」时入待发队列的**补发**文本。
// 它**不是** friendlyAgentError 的六条模板句之一：六条是当场立即发给用户的系统句，
// 这条要等 FlushPendingNotifications 在用户下次开口时才发。
// 只说事实，不承诺不会发生的自动重试（D-3：旧文案「稍后我重试一次」从未兑现）。
const agentRetryQueueText = "（刚才那条我没接上。）"

// agentRetryInstantText 是 retryable（429/5xx）时**当场**发出去的一句静态人设短句（批 13B R-6）。
// 与 agent.EmptyReplyFallbackText 同源：空回复时 agent 会把同一句写进进程内 history。
//
// 为什么必须是不调模型的常量句：13A 的裁定是"静默 + 队列"，代价是整回合没回音——
// FlushPendingNotifications 的生产调用点只有 handler 的两条真人回合路径、没有定时器，
// 用户不发下一条就永远补不到，7 天后随队列一起丢。
// 为什么不能用 personaWrap：503 时 ChatWithPersona 打的是同一个 endpoint，必然一起挂，
// 只会原样返回 body，还会把等待时间再翻倍（httpRetryMaxElapsed=20s + httpRetryDelay=2s）。
const agentRetryInstantText = agent.EmptyReplyFallbackText

// agentErrorReply 处理真人回合的 agent 错误。
//
// 返回 handled=true 表示这轮已按「模型暂时不可用」处理完毕（**即时发一句静态人设短句**），
// **调用点必须直接 return**，不得再把 reply 交给 deliverChatTaskResult ——
// 那个函数会把空串换成 emptyReplyFallback（一句「走神了」的系统句），就成了重复出站。
//
// 批 13B R-6 改的是"即时那一半"：retryable 不再整回合静默。补发队列只在
// 即时那句发送失败时入队（D-2：都成功还入队 ⇒ 用户下次开口收到同义双发）。
func (h *Handler) agentErrorReply(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, point string, err error) (handled bool, reply string) {
	assertAgentErrorPoint(point)
	retryable, kind := classifyAgentError(err)
	log.Printf("[agent-error] point=%s account_id=%d user_id=%s retryable=%t kind=%s err=%v",
		point, h.AccountID(), h.dataUser(msg.FromUserID), retryable, kind, err)
	if !retryable {
		return false, friendlyAgentError(err)
	}
	// 只有即时那条真的发不出去才入补发队列；否则用户下次开口会再收到一条
	// 同义气泡（D-2 现网 19:21:59/19:22:00 双发）。
	if serr := SendTextReply(ctx, client, msg.FromUserID, agentRetryInstantText, msg.ContextToken, ""); serr != nil {
		// 即时那句发不出去也不能把整回合变静默：入队＋退回报错文本让调用点按普通回复出站。
		if qerr := EnqueuePendingNotification(client.BotID(), msg.FromUserID, agentRetryQueueText); qerr != nil {
			log.Printf("[agent-error] point=%s enqueue failed account_id=%d user_id=%s: %v",
				point, h.AccountID(), h.dataUser(msg.FromUserID), qerr)
		}
		log.Printf("[agent-error] point=%s instant notice failed account_id=%d user_id=%s: %v",
			point, h.AccountID(), h.dataUser(msg.FromUserID), serr)
		return false, friendlyAgentError(err)
	}
	log.Printf("[agent-error] point=%s account_id=%d user_id=%s instant_outbound=1 queue=0 kind=%s",
		point, h.AccountID(), h.dataUser(msg.FromUserID), kind)
	return true, ""
}

// emptyReplyFallback answers when the model returns an empty turn.
//
// 批 13H（P0-10）改掉了旧形状：旧实现是**让模型自己生成一句"请对方再说一遍"**，
// 现网 12-05 的取证里那半条正是"用户同一天把同一句话重发 3 次"的直接来源，而且
// 空返回时 ChatWithPersona 打的是同一个 endpoint，只会原样失败并把等待时间翻倍
// （同 13B R-6 的理由）。现在改成与 agent-error 同形状的**先应一声＋入补发队列**，
// 用户原话由 `chatWithLimit` 留在历史里（下一轮仍含该句），不再要求对方重讲。
//
// B12（P1-69）：这句是真的发到屏幕上过的话，可它以前只走发送层、不进
// chat_session_messages（现网 12-09 库里 id 29 就是那条没有 assistant 配对的孤立
// user 行）⇒ 下一轮她不知道自己刚说过"卡了一下"，屏幕上发生过的事在历史里不存在。
// 现在从聊天回合同一个写入口落库；发送失败时调用点会入补发队列，那句迟早也会到。
//
// userID 由调用点传入：发送层 context 里没有任何用户身份，从 ctx 里取不到（v1 fix.3
// 同形）；归属键就是隔离键，拿不到的 user= 等于一根恒空探针。
func (h *Handler) emptyReplyFallback(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage) string {
	userID := h.dataUser(msg.FromUserID)
	// 被吞掉的用户原话在库里没有任何记录，这条日志是唯一能按账号数出发生次数的地方。
	log.Printf("[empty-fallback] account_id=%d user=%s", h.AccountID(), userID)
	// 入队不在这里做：调用点知道即时那句发没发出去，只有失败才入队（D-2）。
	h.recordChatSessionTurn(userID, h.chatSessionForOutbound(userID, ""), "", agentRetryInstantText)
	return agentRetryInstantText
}
