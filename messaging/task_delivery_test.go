package messaging

import (
	"errors"
	"strings"
	"testing"
)

func TestDeliverTaskResultPartsReportsAllFailuresAndStillSendsText(t *testing.T) {
	var paths, urls []string
	textCalls := 0
	err := deliverTaskResultParts(taskDeliveryResult{
		Text: "结果", Attachments: []string{"/a", "/b"}, ImageURLs: []string{"https://img"}, MediaURL: "https://media",
	},
		func() error { textCalls++; return nil },
		func(path string) error {
			paths = append(paths, path)
			if path == "/a" {
				return errors.New("附件失败")
			}
			return nil
		},
		func(url string) error {
			urls = append(urls, url)
			if url == "https://img" {
				return errors.New("图片失败")
			}
			return nil
		},
	)
	if err == nil || !strings.Contains(err.Error(), "附件失败") || !strings.Contains(err.Error(), "图片失败") {
		t.Fatalf("delivery error lost an earlier failure: %v", err)
	}
	if textCalls != 1 || len(paths) != 2 || len(urls) != 2 {
		t.Fatalf("text=%d paths=%v urls=%v", textCalls, paths, urls)
	}
}

func TestDeliverTaskResultPartsSucceedsWithoutMedia(t *testing.T) {
	if err := deliverTaskResultParts(taskDeliveryResult{Text: "only text"}, func() error { return nil }, func(string) error {
		t.Fatal("unexpected path send")
		return nil
	}, func(string) error {
		t.Fatal("unexpected URL send")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
