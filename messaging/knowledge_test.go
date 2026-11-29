package messaging

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastclaw-ai/weclaw/internal/store"
)

func TestKnowledgeManagerAddSearchDelete(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	manager := NewKnowledgeManager(db)
	document, err := manager.AddText(scopedU1, "服务器手册", "服务器备份流程：先停止服务，再复制配置和数据库。", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.AddText(scopedU2, "其他用户", "备份流程完全不同。", ""); err != nil {
		t.Fatal(err)
	}
	hits, err := manager.Search(scopedU1, "备份流程", 5)
	if err != nil || len(hits) != 1 || hits[0].DocumentID != document.ID {
		t.Fatalf("hits=%#v err=%v", hits, err)
	}
	result, err := manager.SearchKnowledge(context.Background(), scopedU1, "备份", 5)
	if err != nil || !strings.Contains(result, "仅作参考资料") || !strings.Contains(result, "服务器手册") {
		t.Fatalf("result=%q err=%v", result, err)
	}
	ok, err := manager.Delete(scopedU1, document.ID[:8])
	if err != nil || !ok {
		t.Fatalf("delete ok=%v err=%v", ok, err)
	}
	hits, _ = manager.Search(scopedU1, "备份", 5)
	if len(hits) != 0 {
		t.Fatalf("hits after delete=%#v", hits)
	}
}

func TestKnowledgeManagerAddTextFile(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "weclaw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	manager := NewKnowledgeManager(db)
	path := filepath.Join(t.TempDir(), "notes.md")
	if err := os.WriteFile(path, []byte("# 项目说明\n\n数据库使用 SQLite。"), 0o600); err != nil {
		t.Fatal(err)
	}
	document, err := manager.AddFile(scopedU1, path, "notes.md")
	if err != nil {
		t.Fatal(err)
	}
	hits, err := manager.Search(scopedU1, "SQLite", 5)
	if err != nil || len(hits) != 1 || hits[0].DocumentID != document.ID {
		t.Fatalf("hits=%#v err=%v", hits, err)
	}
}

func TestChunkKnowledgeOverlaps(t *testing.T) {
	content := strings.Repeat("资料内容", 400)
	chunks := chunkKnowledge(content)
	if len(chunks) < 2 {
		t.Fatalf("chunks=%d, want multiple", len(chunks))
	}
	for i := 1; i < len(chunks); i++ {
		previous := []rune(chunks[i-1].Content)
		current := []rune(chunks[i].Content)
		if len(previous) < knowledgeChunkOverlap || len(current) < knowledgeChunkOverlap {
			t.Fatal("chunk too short for overlap")
		}
		if string(previous[len(previous)-knowledgeChunkOverlap:]) != string(current[:knowledgeChunkOverlap]) {
			t.Fatalf("chunks %d and %d do not overlap", i-1, i)
		}
	}
}
