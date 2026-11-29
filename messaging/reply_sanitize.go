package messaging

import (
	"path/filepath"
	"regexp"
	"strings"
)

var serverPathPattern = regexp.MustCompile(`(?:/home/|/root/|/tmp/|/var/|/opt/|/usr/local/)[^\s"'<>|，。！？；：、()\[\]{}]+`)

func sanitizeUserReply(text string) string {
	return serverPathPattern.ReplaceAllStringFunc(text, func(path string) string {
		return filepath.Base(strings.TrimRight(path, `/\`))
	})
}
