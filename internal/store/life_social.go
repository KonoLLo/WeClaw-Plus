package store

import (
	"time"
)

// 人生底座 P1-2：社会关系与隐私事实。所有查询/替换都必须带
// account_id + user_id；生活事实不与用户记忆混表。

type LifeSocialTie struct {
	ID           int64
	Name         string
	Role         string
	Closeness    int
	LastContact  string
	Obligation   string
	ObligationAt time.Time
	Visibility   string
	UpdatedAt    time.Time
}

func (d *DB) ReplaceLifeSocialTies(accountID int64, userID string, ties []LifeSocialTie) error {
	tx, err := d.memDB().Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM life_social_ties WHERE account_id=? AND user_id=?`, accountID, userID); err != nil {
		return err
	}
	now := time.Now().Unix()
	for _, tie := range ties {
		visibility := tie.Visibility
		if visibility == "" {
			visibility = "public"
		}
		updated := tie.UpdatedAt
		if updated.IsZero() {
			updated = time.Unix(now, 0)
		}
		obligationAt := tie.ObligationAt.Unix()
		if tie.ObligationAt.IsZero() {
			obligationAt = 0
		}
		if _, err := tx.Exec(`INSERT INTO life_social_ties(account_id, user_id, name, role, closeness,
			last_contact, obligation, obligation_at, visibility, updated_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			accountID, userID, tie.Name, tie.Role, tie.Closeness, tie.LastContact, tie.Obligation, obligationAt, visibility, updated.Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) ListLifeSocialTies(accountID int64, userID string) ([]LifeSocialTie, error) {
	rows, err := d.memDB().Query(`SELECT id, name, role, closeness, last_contact, obligation, obligation_at, visibility, updated_at
		FROM life_social_ties WHERE account_id=? AND user_id=? ORDER BY closeness DESC, id`, accountID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ties []LifeSocialTie
	for rows.Next() {
		var tie LifeSocialTie
		var obligationAt, updated int64
		if err := rows.Scan(&tie.ID, &tie.Name, &tie.Role, &tie.Closeness, &tie.LastContact,
			&tie.Obligation, &obligationAt, &tie.Visibility, &updated); err != nil {
			return nil, err
		}
		if obligationAt > 0 {
			tie.ObligationAt = fromUnix(obligationAt)
		}
		tie.UpdatedAt = fromUnix(updated)
		ties = append(ties, tie)
	}
	return ties, rows.Err()
}

type LifePrivateFact struct {
	ID         int64
	Text       string
	Visibility string
	ExpiresDay string
	CreatedAt  time.Time
}

func (d *DB) ReplaceLifePrivateFacts(accountID int64, userID string, facts []LifePrivateFact) error {
	tx, err := d.memDB().Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM life_private_facts WHERE account_id=? AND user_id=?`, accountID, userID); err != nil {
		return err
	}
	now := time.Now().Unix()
	for _, fact := range facts {
		visibility := fact.Visibility
		if visibility == "" {
			visibility = "familiar"
		}
		created := fact.CreatedAt
		if created.IsZero() {
			created = time.Unix(now, 0)
		}
		if _, err := tx.Exec(`INSERT INTO life_private_facts(account_id, user_id, text, visibility,
			expires_day, created_at) VALUES(?, ?, ?, ?, ?, ?)`,
			accountID, userID, fact.Text, visibility, fact.ExpiresDay, created.Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) ListLifePrivateFacts(accountID int64, userID string) ([]LifePrivateFact, error) {
	rows, err := d.memDB().Query(`SELECT id, text, visibility, expires_day, created_at
		FROM life_private_facts WHERE account_id=? AND user_id=? ORDER BY id`, accountID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var facts []LifePrivateFact
	for rows.Next() {
		var fact LifePrivateFact
		var created int64
		if err := rows.Scan(&fact.ID, &fact.Text, &fact.Visibility, &fact.ExpiresDay, &created); err != nil {
			return nil, err
		}
		fact.CreatedAt = fromUnix(created)
		facts = append(facts, fact)
	}
	return facts, rows.Err()
}
