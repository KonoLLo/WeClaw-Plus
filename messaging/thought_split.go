package messaging

import (
	"errors"
	"strings"
	"unicode"
)

var errThoughtLeak = errors.New("内心戏标签不完整")

// splitThoughtReply 从模型输出里剥离 <thought> 内心戏，只返回用户可见的回复。
// 规则：括号配对扫描，不用简单替换；任何残缺标签都视为泄露风险，调用方应走兜底。
func splitThoughtReply(raw string) (thought string, reply string, err error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", "", errors.New("空回复")
	}
	hasThought := strings.Contains(text, "<thought")
	hasReply := strings.Contains(text, "<reply")

	// 完全不带标签：视为普通回复，保持兼容。
	if !hasThought && !hasReply {
		return "", text, nil
	}

	// 1) 剥离所有完整的 <thought>…</thought>（含 reply 内部的嵌套块）。
	var thoughts []string
	for {
		start := strings.Index(text, "<thought")
		if start < 0 {
			break
		}
		openEnd := strings.Index(text[start:], ">")
		if openEnd < 0 {
			return "", "", errThoughtLeak
		}
		openEnd += start + 1
		closeRel := strings.Index(text[openEnd:], "</thought>")
		if closeRel < 0 {
			return "", "", errThoughtLeak
		}
		closeStart := openEnd + closeRel
		inner := strings.TrimSpace(text[openEnd:closeStart])
		if inner != "" {
			thoughts = append(thoughts, inner)
		}
		text = text[:start] + text[closeStart+len("</thought>"):]
	}

	// 2) 取第一个 <reply> 到最后一个 </reply>。
	if hasReply {
		open := strings.Index(text, "<reply")
		if open < 0 {
			return "", "", errThoughtLeak
		}
		openEnd := strings.Index(text[open:], ">")
		if openEnd < 0 {
			return "", "", errThoughtLeak
		}
		openEnd += open + 1
		closeIdx := strings.LastIndex(text, "</reply>")
		if closeIdx < openEnd {
			return "", "", errThoughtLeak
		}
		reply = text[openEnd:closeIdx]
	} else {
		reply = text
	}

	// 3) 清掉残留标签（用户注入/模型重复输出都可能留下）。
	for _, tag := range []string{"<reply>", "</reply>", "<thought>", "</thought>"} {
		reply = strings.ReplaceAll(reply, tag, "")
	}
	reply = stripTagFragments(reply)
	reply = strings.TrimSpace(reply)
	if !hasMeaningfulRune(reply) {
		return "", "", errors.New("回复为空")
	}
	return strings.TrimSpace(strings.Join(thoughts, "\n")), reply, nil
}

// stripTagFragments 去掉不完整标签碎片，如 "<reply"、"</thought"。
func stripTagFragments(text string) string {
	for {
		changed := false
		for _, marker := range []string{"<reply", "</reply", "<thought", "</thought"} {
			if idx := strings.Index(text, marker); idx >= 0 {
				end := strings.Index(text[idx:], ">")
				if end < 0 {
					text = text[:idx]
				} else {
					text = text[:idx] + text[idx+end+1:]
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
		start := strings.Index(text, "<thought")
		if start < 0 {
			break
		}
		openRel := strings.Index(text[start:], ">")
		if openRel < 0 {
			text = text[:start]
			break
		}
		openEnd := start + openRel + 1
		closeRel := strings.Index(text[openEnd:], "</thought>")
		if closeRel < 0 {
			tail := text[openEnd:]
			if r := strings.Index(tail, "<reply"); r >= 0 {
				if thought == "" {
					thought = strings.TrimSpace(tail[:r])
				}
				text = text[:start] + tail[r:]
			} else {
				if thought == "" {
					thought = strings.TrimSpace(tail)
				}
				text = text[:start]
			}
			break
		}
		closeStart := openEnd + closeRel
		if thought == "" {
			thought = strings.TrimSpace(text[openEnd:closeStart])
		}
		text = text[:start] + text[closeStart+len("</thought>"):]
	}
	if i := strings.Index(text, "<reply>"); i >= 0 {
		rest := text[i+len("<reply>"):]
		if j := strings.Index(rest, "</reply>"); j >= 0 {
			rest = rest[:j]
		}
		text = rest
	}
	text = strings.ReplaceAll(text, "</reply>", "")
	text = stripTagFragments(text)
	text = strings.TrimSpace(text)
	if !hasMeaningfulRune(text) {
		return thought, ""
	}
	return thought, text
}
