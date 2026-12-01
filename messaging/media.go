package messaging

import (
	"context"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/fastclaw-ai/weclaw/ilink"
)

// reMarkdownImage matches markdown image syntax: ![alt](url)
var reMarkdownImage = regexp.MustCompile(`!\[[^\]]*\]\(([^)]+)\)`)

// ExtractImageURLs extracts image URLs from markdown text.
func ExtractImageURLs(text string) []string {
	matches := reMarkdownImage.FindAllStringSubmatch(text, -1)
	var urls []string
	for _, m := range matches {
		url := strings.TrimSpace(m[1])
		if strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") {
			urls = append(urls, url)
		}
	}
	return urls
}

// ValidateRemoteMediaURL rejects local paths and URLs that could reach private
// services through a direct connection, DNS answer or redirect.
func ValidateRemoteMediaURL(raw string) error {
	if _, err := validateWebURL(raw); err != nil {
		return fmt.Errorf("媒体地址被安全策略拦截")
	}
	return nil
}

// SendMediaFromURL sends a local file or downloads from a URL and sends it as a media message.
func SendMediaFromURL(ctx context.Context, client *ilink.Client, toUserID, mediaURL, contextToken string) error {
	// Check if it's a local file
	if _, err := os.Stat(mediaURL); err == nil {
		return SendMediaFromPath(ctx, client, toUserID, mediaURL, contextToken)
	}
	// Must be a valid HTTP URL to download
	if !strings.HasPrefix(mediaURL, "http://") && !strings.HasPrefix(mediaURL, "https://") {
		return fmt.Errorf("不支持的媒体地址（既不是本地文件也不是 HTTP 地址）：%s", mediaURL)
	}
	data, contentType, err := downloadFile(ctx, mediaURL)
	if err != nil {
		return fmt.Errorf("下载 %s 失败：%w", mediaURL, err)
	}

	return sendMediaData(ctx, client, toUserID, filenameFromURL(mediaURL), mediaURL, data, contentType, contextToken)
}

// SendMediaFromPath reads a local file and sends it as a media message.
func SendMediaFromPath(ctx context.Context, client *ilink.Client, toUserID, path, contextToken string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("读取 %s 失败：%w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("媒体路径不是普通文件：%s", path)
	}
	if info.Size() > mediaDownloadMaxBytes {
		return fmt.Errorf("媒体文件超过 %d 字节", mediaDownloadMaxBytes)
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("读取 %s 失败：%w", path, err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, mediaDownloadMaxBytes+1))
	if err != nil {
		return fmt.Errorf("读取 %s 失败：%w", path, err)
	}
	if len(data) > mediaDownloadMaxBytes {
		return fmt.Errorf("媒体文件超过 %d 字节", mediaDownloadMaxBytes)
	}

	return sendMediaData(ctx, client, toUserID, filepath.Base(path), path, data, inferContentType(path), contextToken)
}

// SendMediaFromPathWithin sends a local file only when it stays inside one of
// roots, reading from the already-open file handle. A symlink swapped after the
// path check cannot escape the allowed directories, unlike SendMediaFromPath.
func SendMediaFromPathWithin(ctx context.Context, client *ilink.Client, toUserID, path string, roots []string, contextToken string) error {
	file, info, err := openAttachmentWithinRoots(path, roots)
	if err != nil {
		return err
	}
	defer file.Close()
	if info.Size() > mediaDownloadMaxBytes {
		return fmt.Errorf("媒体文件超过 %d 字节", mediaDownloadMaxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(file, mediaDownloadMaxBytes+1))
	if err != nil {
		return fmt.Errorf("读取 %s 失败：%w", path, err)
	}
	if len(data) > mediaDownloadMaxBytes {
		return fmt.Errorf("媒体文件超过 %d 字节", mediaDownloadMaxBytes)
	}
	return sendMediaData(ctx, client, toUserID, filepath.Base(path), path, data, inferContentType(path), contextToken)
}

func sendMediaData(ctx context.Context, client *ilink.Client, toUserID, fileName, source string, data []byte, contentType, contextToken string) error {
	if fileName == "" {
		fileName = "file"
	}
	if contextToken == "" {
		token, err := ilink.LoadContextToken(client.BotID(), toUserID)
		if err != nil {
			return fmt.Errorf("加载会话令牌失败：%w", err)
		}
		contextToken = token
	}

	cdnMediaType, itemType := classifyMedia(contentType, source, data)

	log.Printf("[media] uploading %s (%s, %d bytes) for %s", source, contentType, len(data), toUserID)

	uploaded, err := UploadFileToCDN(ctx, client, data, toUserID, cdnMediaType)
	if err != nil {
		return fmt.Errorf("上传到 CDN 失败：%w", err)
	}

	media := &ilink.MediaInfo{
		EncryptQueryParam: uploaded.DownloadParam,
		AESKey:            AESKeyToBase64(uploaded.AESKeyHex),
		EncryptType:       1,
	}

	var item ilink.MessageItem
	switch itemType {
	case ilink.ItemTypeImage:
		item = ilink.MessageItem{
			Type: ilink.ItemTypeImage,
			ImageItem: &ilink.ImageItem{
				Media:   media,
				MidSize: uploaded.CipherSize,
			},
		}
	case ilink.ItemTypeVideo:
		item = ilink.MessageItem{
			Type: ilink.ItemTypeVideo,
			VideoItem: &ilink.VideoItem{
				Media:     media,
				VideoSize: uploaded.CipherSize,
			},
		}
	default:
		item = ilink.MessageItem{
			Type: ilink.ItemTypeFile,
			FileItem: &ilink.FileItem{
				Media:    media,
				FileName: fileName,
				Len:      fmt.Sprintf("%d", uploaded.FileSize),
			},
		}
	}

	req := &ilink.SendMessageRequest{
		Msg: ilink.SendMsg{
			FromUserID:   client.BotID(),
			ToUserID:     toUserID,
			ClientID:     NewClientID(),
			MessageType:  ilink.MessageTypeBot,
			MessageState: ilink.MessageStateFinish,
			ItemList:     []ilink.MessageItem{item},
			ContextToken: contextToken,
		},
		BaseInfo: ilink.BuildBaseInfo(),
	}

	resp, err := client.SendMessage(ctx, req)
	if err != nil {
		return fmt.Errorf("发送媒体消息失败：%w", err)
	}
	if resp.Ret != 0 {
		return fmt.Errorf("发送媒体消息失败：ret=%d，errmsg=%s", resp.Ret, resp.ErrMsg)
	}
	if resp.MessageID != "" {
		mediaPath := ""
		var size int64
		if info, err := os.Stat(source); err == nil && info.Mode().IsRegular() {
			mediaPath = source
			size = info.Size()
		}
		rememberQuoteMedia(client.BotID(), toUserID, "outbound", mediaPath, contentType, fileName, size, resp.MessageID.String())
	}

	log.Printf("[media] sent %s to %s from %s", contentType, toUserID, source)
	return nil
}

func downloadFile(ctx context.Context, rawURL string) ([]byte, string, error) {
	u, err := validateWebURL(rawURL)
	if err != nil {
		return nil, "", fmt.Errorf("媒体地址被安全策略拦截")
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", err
	}

	resp, err := newWebFetchClient(60 * time.Second).Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, mediaDownloadMaxBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > mediaDownloadMaxBytes {
		return nil, "", fmt.Errorf("媒体文件超过 %d 字节", mediaDownloadMaxBytes)
	}

	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = inferContentType(rawURL)
	}

	return data, contentType, nil
}

func classifyMedia(contentType, url string, data []byte) (cdnMediaType int, itemType int) {
	ct := strings.ToLower(contentType)

	if strings.HasPrefix(ct, "image/") || isImageExt(url) {
		return ilink.CDNMediaTypeImage, ilink.ItemTypeImage
	}
	if strings.HasPrefix(ct, "video/") || isVideoExt(url) {
		return ilink.CDNMediaTypeVideo, ilink.ItemTypeVideo
	}
	// 上游常把图片标成 application/octet-stream 且 URL 无扩展名（如 iLink 二维码），
	// 按文件头兜底识别，避免二维码被当成文件发出去。
	if len(data) > 0 {
		if sniffed := http.DetectContentType(data); strings.HasPrefix(sniffed, "image/") {
			return ilink.CDNMediaTypeImage, ilink.ItemTypeImage
		}
	}
	return ilink.CDNMediaTypeFile, ilink.ItemTypeFile
}

func isImageExt(url string) bool {
	ext := strings.ToLower(filepath.Ext(stripQuery(url)))
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".avif", ".heic", ".heif", ".tiff", ".tif":
		return true
	}
	return false
}

func isVideoExt(url string) bool {
	ext := strings.ToLower(filepath.Ext(stripQuery(url)))
	switch ext {
	case ".mp4", ".mov", ".webm", ".mkv", ".avi", ".m4v", ".3gp":
		return true
	}
	return false
}

func inferContentType(url string) string {
	ext := filepath.Ext(stripQuery(url))
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

func filenameFromURL(rawURL string) string {
	u := stripQuery(rawURL)
	name := filepath.Base(u)
	if name == "" || name == "." || name == "/" {
		return "file"
	}
	return name
}

func stripQuery(rawURL string) string {
	if i := strings.IndexByte(rawURL, '?'); i >= 0 {
		return rawURL[:i]
	}
	return rawURL
}
