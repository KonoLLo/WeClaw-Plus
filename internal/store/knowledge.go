package store

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

type Document struct {
	ID         string
	UserID     string
	Name       string
	SourcePath string
	SizeBytes  int64
	CreatedAt  time.Time
}

type KnowledgeChunk struct {
	DocumentID string
	Index      int
	Content    string
}

type SearchHit struct {
	DocumentID string
	Name       string
	Index      int
	Content    string
}

func (d *DB) CreateDocument(document Document, chunks []KnowledgeChunk) error {
	accountID, err := scopedAccountID(document.UserID)
	if err != nil {
		return err
	}
	tx, err := d.memDB().Begin()
	if err != nil {
		return fmt.Errorf("开始知识库事务失败：%w", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO kb_documents(account_id, id, user_id, name, source_path, size_bytes, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)`, accountID, document.ID, document.UserID, document.Name, document.SourcePath,
		document.SizeBytes, unixTime(document.CreatedAt)); err != nil {
		return fmt.Errorf("写入资料失败：%w", err)
	}
	stmt, err := tx.Prepare(`INSERT INTO kb_chunks_fts(account_id, user_id, document_id, chunk_index, content)
		VALUES(?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("准备知识库索引失败：%w", err)
	}
	defer stmt.Close()
	for _, chunk := range chunks {
		if strings.TrimSpace(chunk.Content) == "" {
			continue
		}
		if _, err := stmt.Exec(accountID, document.UserID, document.ID, chunk.Index, chunk.Content); err != nil {
			return fmt.Errorf("写入知识库索引失败：%w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交知识库事务失败：%w", err)
	}
	return nil
}

func (d *DB) ListDocuments(userID string, limit int) ([]Document, error) {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := d.memDB().Query(`SELECT id, user_id, name, source_path, size_bytes, created_at
		FROM kb_documents WHERE account_id=? AND user_id=? ORDER BY created_at DESC LIMIT ?`, accountID, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("读取资料列表失败：%w", err)
	}
	defer rows.Close()
	var documents []Document
	for rows.Next() {
		var document Document
		var createdAt int64
		if err := rows.Scan(&document.ID, &document.UserID, &document.Name, &document.SourcePath,
			&document.SizeBytes, &createdAt); err != nil {
			return nil, fmt.Errorf("读取资料失败：%w", err)
		}
		document.CreatedAt = time.Unix(createdAt, 0).UTC()
		documents = append(documents, document)
	}
	return documents, rows.Err()
}

func (d *DB) CountDocuments(userID string) (int, error) {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return 0, err
	}
	var count int
	err = d.memDB().QueryRow(`SELECT COUNT(*) FROM kb_documents WHERE account_id=? AND user_id=?`, accountID, userID).Scan(&count)
	return count, err
}

func (d *DB) DeleteDocument(userID, id string) error {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return err
	}
	tx, err := d.memDB().Begin()
	if err != nil {
		return fmt.Errorf("开始删除资料事务失败：%w", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM kb_chunks_fts WHERE account_id=? AND document_id=?`, accountID, id); err != nil {
		return fmt.Errorf("删除资料索引失败：%w", err)
	}
	if _, err := tx.Exec(`DELETE FROM kb_documents WHERE account_id=? AND id=?`, accountID, id); err != nil {
		return fmt.Errorf("删除资料失败：%w", err)
	}
	return tx.Commit()
}

func (d *DB) SearchChunks(userID, query string, limit int) ([]SearchHit, error) {
	accountID, err := scopedAccountID(userID)
	if err != nil {
		return nil, err
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 5
	}
	var rows *sql.Rows
	if utf8.RuneCountInString(query) < 3 {
		rows, err = d.memDB().Query(`SELECT d.id, d.name, f.chunk_index, f.content
			FROM kb_chunks_fts f JOIN kb_documents d ON d.id=f.document_id
			WHERE f.account_id=? AND f.user_id=? AND d.account_id=? AND instr(f.content, ?)>0
			ORDER BY f.chunk_index LIMIT ?`, accountID, userID, accountID, query, limit)
	} else {
		quoted := `"` + strings.ReplaceAll(query, `"`, `""`) + `"`
		rows, err = d.memDB().Query(`SELECT d.id, d.name, f.chunk_index, f.content, bm25(kb_chunks_fts)
			FROM kb_chunks_fts f JOIN kb_documents d ON d.id=f.document_id
			WHERE f.account_id=? AND f.user_id=? AND d.account_id=? AND kb_chunks_fts MATCH ?
			ORDER BY bm25(kb_chunks_fts) LIMIT ?`, accountID, userID, accountID, quoted, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("搜索知识库失败：%w", err)
	}
	defer rows.Close()
	var hits []SearchHit
	for rows.Next() {
		var hit SearchHit
		if utf8.RuneCountInString(query) < 3 {
			if err := rows.Scan(&hit.DocumentID, &hit.Name, &hit.Index, &hit.Content); err != nil {
				return nil, fmt.Errorf("读取搜索结果失败：%w", err)
			}
		} else {
			var rank float64
			if err := rows.Scan(&hit.DocumentID, &hit.Name, &hit.Index, &hit.Content, &rank); err != nil {
				return nil, fmt.Errorf("读取搜索结果失败：%w", err)
			}
		}
		hits = append(hits, hit)
	}
	return hits, rows.Err()
}
