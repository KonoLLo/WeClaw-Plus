package messaging

import "strings"

// formatCommandOutput is the only command-output layout: a literal ## title,
// a blank line, then one text fence with one item per line.
func formatCommandOutput(title string, lines []string) string {
	var b strings.Builder
	b.WriteString("## ")
	b.WriteString(strings.TrimSpace(title))
	b.WriteString("\n\n```text\n")
	b.WriteString(strings.Join(lines, "\n"))
	b.WriteString("\n```")
	return b.String()
}

// formatCommandProse keeps natural-language bodies out of the copyable fence.
// It is the other half of the command-output layout, not a second hand-rolled
// assembly: both shapes live only in this file.
func formatCommandProse(title, body string) string {
	title = strings.TrimSpace(title)
	body = strings.TrimSpace(body)
	if body == "" {
		return "## " + title
	}
	return "## " + title + "\n\n" + body
}
