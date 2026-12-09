package messaging

import (
	"context"
	"log"
	"sync/atomic"

	"github.com/fastclaw-ai/weclaw/ilink"
)

// errorNoticesEnabled 默认开（P1-62）：装完就能看见失败回执，只有配置里显式写
// "error_notices": false 才关。atomic.Bool 的零值是 false，所以缺省值必须在 init 钉住。
var errorNoticesEnabled atomic.Bool

func init() { errorNoticesEnabled.Store(true) }

// ConfigureErrorNotices toggles user-facing failure notices. Errors are always
// logged; when disabled, transient media failures stay out of the chat.
func ConfigureErrorNotices(enabled bool) {
	errorNoticesEnabled.Store(enabled)
	log.Printf("[handler] user-facing error notices: %t", enabled)
}

func (h *Handler) sendFailureNotice(ctx context.Context, client *ilink.Client, msg ilink.WeixinMessage, text, clientID string) {
	if !errorNoticesEnabled.Load() {
		log.Printf("[handler] failure notice suppressed for %s: %s", msg.FromUserID, text)
		return
	}
	if err := SendTextReply(ctx, client, msg.FromUserID, text, msg.ContextToken, clientID); err != nil {
		log.Printf("[handler] failed to send failure notice to %s: %v", msg.FromUserID, err)
	}
}
