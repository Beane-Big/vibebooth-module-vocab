package main

import (
	"context"
	_ "embed"
	"encoding/json"
)

//go:embed deck/legacy-example-lengths.json
var legacyExampleLengths []byte

// 补句会在旧页码之前插入卡片，一次性把续学位置映射回原单词和原例句。
func (s *Store) migrateExamplePositions(ctx context.Context, all *Deck) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version >= 1 {
		return err
	}
	var oldLengths map[string]int
	if err := json.Unmarshal(legacyExampleLengths, &oldLengths); err != nil {
		return err
	}
	if version < 0 {
		var original Deck
		if err := json.Unmarshal(coreDeck, &original); err != nil {
			return err
		}
		oldLengths = make(map[string]int, len(original.Words))
		for _, word := range original.Words {
			oldLengths[word.W] = len(word.Ex)
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+planCols+` FROM plans WHERE pos > 0`)
	if err != nil {
		return err
	}
	positions := map[int]int{}
	for rows.Next() {
		plan, err := scanPlan(rows)
		if err != nil {
			rows.Close()
			return err
		}
		next := remapExamplePosition(plan, all, oldLengths)
		if next != plan.Pos {
			positions[plan.ID] = next
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for id, pos := range positions {
		if _, err := tx.ExecContext(ctx, `UPDATE plans SET pos = ? WHERE id = ?`, pos, id); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 1`); err != nil {
		return err
	}
	return tx.Commit()
}

func remapExamplePosition(plan *Plan, all *Deck, oldLengths map[string]int) int {
	remaining, next := plan.Pos, 0
	for _, key := range plan.Words {
		word := all.Get(key)
		oldLength, ok := oldLengths[key]
		if word == nil {
			// 下架的旧词仍占用原页码；停在下架词上时接着学下一个词。
			if ok {
				remaining = max(0, remaining-1-min(plan.Examples, oldLength))
			}
			continue
		}
		if !ok {
			oldLength = len(word.Ex)
		}
		oldPages := 1 + min(plan.Examples, oldLength)
		newPages := 1 + min(plan.Examples, len(word.Ex))
		if remaining < oldPages {
			return next + min(remaining, newPages-1)
		}
		remaining -= oldPages
		next += newPages
	}
	return max(0, next-1)
}
