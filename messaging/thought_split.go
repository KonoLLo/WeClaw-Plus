package messaging

import (
	"errors"
	"log"
	"strings"
	"unicode"
)

var errThoughtLeak = errors.New("内心戏标签不完整")

const (
	tagThought = "thought"
	tagReply   = "reply"
)

// tagHit 描述一个标签在原文里的位置。
type tagHit struct {
	start      int  // '<' 的下标
	innerStart int  // 开标签 '>' 之后
	end        int  // 标签整体结束（'>' 之后）
	found      bool // 找到了标签名
	closed     bool // 找到了配对的 '>'
}

func isTagSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

// hasPrefixFold 做 ASCII 大小写不敏感的前缀比较；标签名是纯 ASCII，不动 Unicode 长度。
func hasPrefixFold(s, prefix string) bool {
	if len(s) < len(prefix) {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		a, b := s[i], prefix[i]
		if a >= 'A' && a <= 'Z' {
			a += 'a' - 'A'
		}
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

// findTag 在 s[from:] 里找 <name …> 或 </name …>。
// 大小写不敏感；容忍 < name>、</ name>、<name attr="v">、<name >。
// 标签名后必须是 '>'、'/' 或空白，避免把 <thoughtful>、<replyx> 误判成标签。
// last=true 时取最后一个匹配（保持旧代码对 </reply> 用 LastIndex 的语义）。
func findTag(s, name string, closing bool, from int, last bool) tagHit {
	hit := tagHit{start: -1}
	if from < 0 {
		from = 0
	}
	for i := from; i < len(s); i++ {
		if s[i] != '<' {
			continue
		}
		j := i + 1
		for j < len(s) && isTagSpace(s[j]) {
			j++
		}
		if closing {
			if j >= len(s) || s[j] != '/' {
				continue
			}
			j++
			for j < len(s) && isTagSpace(s[j]) {
				j++
			}
		}
		if !hasPrefixFold(s[j:], name) {
			continue
		}
		k := j + len(name)
		if k < len(s) {
			c := s[k]
			if c != '>' && c != '/' && !isTagSpace(c) {
				continue
			}
		}
		gt := strings.IndexByte(s[k:], '>')
		if gt < 0 {
			// 标签开了但没闭合：记下来交给调用方判泄露，不覆盖已找到的闭合标签。
			if !last || !hit.found {
				hit = tagHit{start: i, innerStart: -1, end: -1, found: true, closed: false}
			}
			continue
		}
		end := k + gt + 1
		hit = tagHit{start: i, innerStart: end, end: end, found: true, closed: true}
		if !last {
			return hit
		}
	}
	return hit
}

func hasTag(s, name string, closing bool) bool {
	return findTag(s, name, closing, 0, false).found
}

// hasAnyTag 报告文本里是否出现 thought/reply 的任意标签（含大小写、空格、属性变体）。
func hasAnyTag(s string) bool {
	return hasTag(s, tagThought, false) || hasTag(s, tagThought, true) ||
		hasTag(s, tagReply, false) || hasTag(s, tagReply, true)
}

// modelOutboundText 是「模型原始输出 → 用户可见出站文本」的唯一收口。
//
// 语义：raw 进来，(visible, thought, stripped) 出去。
//   - stripped=false：原文里没有任何 thought/reply 标签，visible 就是 TrimSpace 后的原文，
//     调用方照发即可（正对照，绝不能被改动）。
//   - stripped=true ：标签已剥干净；visible 可能为空串（模型只吐了内心独白，或标签残缺
//     剥不出正文），此时由调用方决定兜底，绝不允许把空串直接发给用户。
//
// 所有「模型输出直接进出站」的调用点都必须走这里，不许各自再拼一套剥标签逻辑：
// 聊天主路径（handler.stripInnerMonologue）、定时任务结果、提醒文案、Vibe 步骤日志、
// 语音歌词。P1-54 就是提醒路径绕过收口、把 <thought> 原文发到了用户微信。
func modelOutboundText(raw string) (visible, thought string, stripped bool) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", "", false
	}
	if !hasAnyTag(text) {
		return text, "", false
	}
	if th, reply, err := splitThoughtReply(text); err == nil {
		return reply, th, true
	}
	// 标签残缺：尽力救回正文；救不回就返回空串，交给调用方兜底。
	th, reply := salvageThoughtReply(text)
	if strings.TrimSpace(reply) != "" {
		log.Printf("[oxyz] salvaged reply from malformed thought tags")
	}
	return reply, th, true
}

// splitThoughtReply 从模型输出里剥离 <thought> 内心戏，只返回用户可见的回复。
// 规则：括号配对扫描，不用简单替换；任何残缺标签都视为泄露风险，调用方应走兜底。
func splitThoughtReply(raw string) (thought string, reply string, err error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", "", errors.New("空回复")
	}
	hasThought := hasTag(text, tagThought, false)
	hasReply := hasTag(text, tagReply, false)

	// 完全不带标签：视为普通回复，保持兼容。
	if !hasThought && !hasReply {
		return "", text, nil
	}

	// 1) 剥离所有完整的 <thought>…</thought>（含 reply 内部的嵌套块）。
	var thoughts []string
	for {
		open := findTag(text, tagThought, false, 0, false)
		if !open.found {
			break
		}
		if !open.closed {
			return "", "", errThoughtLeak
		}
		closer := findTag(text, tagThought, true, open.innerStart, false)
		if !closer.found {
			return "", "", errThoughtLeak
		}
		inner := strings.TrimSpace(text[open.innerStart:closer.start])
		if inner != "" {
			thoughts = append(thoughts, inner)
		}
		text = text[:open.start] + text[closer.end:]
	}

	// 2) 取第一个 <reply> 到最后一个 </reply>。
	if hasReply {
		open := findTag(text, tagReply, false, 0, false)
		if !open.found || !open.closed {
			return "", "", errThoughtLeak
		}
		closer := findTag(text, tagReply, true, open.innerStart, true)
		if !closer.found {
			return "", "", errThoughtLeak
		}
		reply = text[open.innerStart:closer.start]
	} else {
		reply = text
	}

	// 3) 清掉残留标签与残片（用户注入/模型重复输出都可能留下）。
	reply = stripTagFragments(reply)
	reply = strings.TrimSpace(reply)
	if !hasMeaningfulRune(reply) {
		return "", "", errors.New("回复为空")
	}
	return strings.TrimSpace(strings.Join(thoughts, "\n")), reply, nil
}

// stripTagFragments 去掉残留标签与不完整标签碎片，如 "<reply"、"</thought"。
// 每次迭代都会让 text 严格变短，故必然终止。
func stripTagFragments(text string) string {
	for {
		changed := false
		for _, name := range []string{tagReply, tagThought} {
			for _, closing := range []bool{false, true} {
				hit := findTag(text, name, closing, 0, false)
				if !hit.found {
					continue
				}
				if !hit.closed {
					text = text[:hit.start]
				} else {
					text = text[:hit.start] + text[hit.end:]
				}
				changed = true
			}
		}
		if !changed {
			return text
		}
	}
}

func hasMeaningfulRune(text string) bool {
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return true
		}
	}
	return false
}

// salvageThoughtReply 在标签残缺时尽力取出用户可见正文，避免整条回复被兜底替换。
// 能救回正文就不要因为标签格式丢掉已经生成的内容。
func salvageThoughtReply(raw string) (thought, reply string) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", ""
	}
	for {
		open := findTag(text, tagThought, false, 0, false)
		if !open.found {
			break
		}
		if !open.closed {
			text = text[:open.start]
			break
		}
		closer := findTag(text, tagThought, true, open.innerStart, false)
		if !closer.found {
			tail := text[open.innerStart:]
			if next := findTag(tail, tagReply, false, 0, false); next.found {
				if thought == "" {
					thought = strings.TrimSpace(tail[:next.start])
				}
				text = text[:open.start] + tail[next.start:]
			} else {
				if thought == "" {
					thought = strings.TrimSpace(tail)
				}
				text = text[:open.start]
			}
			break
		}
		if thought == "" {
			thought = strings.TrimSpace(text[open.innerStart:closer.start])
		}
		text = text[:open.start] + text[closer.end:]
	}
	if open := findTag(text, tagReply, false, 0, false); open.found && open.closed {
		rest := text[open.innerStart:]
		if closer := findTag(rest, tagReply, true, 0, false); closer.found {
			rest = rest[:closer.start]
		}
		text = rest
	}
	text = stripTagFragments(text)
	text = strings.TrimSpace(text)
	if !hasMeaningfulRune(text) {
		return thought, ""
	}
	return thought, text
}
