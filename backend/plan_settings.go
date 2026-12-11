package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

// 学习进度和词库设置一起保存，改选词配置时只重排当前词以后的部分。
func (h *handlers) saveStudySettings(ctx context.Context, user string, next Settings) (Settings, error) {
	next.Normalize()
	tx, err := h.store.db.BeginTx(ctx, nil)
	if err != nil {
		return next, err
	}
	defer tx.Rollback()
	previous, err := readSettings(ctx, tx, user)
	if err != nil {
		return next, err
	}
	changed := previous.PlanWords != next.PlanWords || previous.Order != next.Order || previous.StartN != next.StartN
	if previous.DeckID == next.DeckID && changed {
		if err := h.updateCurrentPlanSelection(ctx, tx, user, previous, &next); err != nil {
			return next, err
		}
	}
	next, err = writeSettings(ctx, tx, user, next)
	if err != nil {
		return next, err
	}
	return next, tx.Commit()
}

func (h *handlers) updateCurrentPlanSelection(ctx context.Context, tx *sql.Tx, user string, previous Settings, next *Settings) error {
	deck := h.learningDeck(*next)
	p, err := scanPlan(tx.QueryRowContext(ctx, currentPlanQuery, user, deck.ID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if p.LearnedAt != nil {
		return nil // 已进入计划测试的词表固定，避免更改测试范围。
	}

	// 保留翻到的词和它之前所有词，页码继续指向原单词。
	protected := 0
	pos := p.Pos
	for i, key := range p.Words {
		entry := h.deck.Get(key)
		if entry == nil {
			continue
		}
		protected = i + 1
		pos -= 1 + min(p.Examples, len(entry.Ex))
		if pos < 0 {
			break
		}
	}
	keys := slices.Clone(p.Words[:protected])
	seen := make(map[string]bool, len(p.Words))
	for _, key := range keys {
		seen[key] = true
	}
	useStart := next.StartN > 0 && next.StartN != previous.StartN
	if !useStart && next.Order == previous.Order {
		for _, key := range p.Words[protected:] {
			if len(keys) >= next.PlanWords {
				break
			}
			if !seen[key] && h.deck.Has(key) {
				keys = append(keys, key)
				seen[key] = true
			}
		}
	}
	if len(keys) < next.PlanWords {
		rows, err := tx.QueryContext(ctx, `SELECT word FROM deck_learned WHERE user_id = ? AND deck_id = ?`, user, deck.ID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				rows.Close()
				return err
			}
			seen[key] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		ordered := deck.Ordered(next.Order, user)
		from := 0
		if useStart {
			from = min(next.StartN-1, len(ordered))
		} else if next.Order == previous.Order && len(keys) > 0 {
			last := keys[len(keys)-1]
			for i, word := range ordered {
				if word.W == last {
					from = i + 1
					break
				}
			}
		}
		originalLength := len(keys)
		for _, word := range ordered[from:] {
			if len(keys) >= next.PlanWords {
				break
			}
			if !seen[word.W] {
				keys = append(keys, word.W)
				seen[word.W] = true
			}
		}
		if useStart && len(keys) > originalLength {
			next.StartN = 0
		}
		// 新起点已超出范围时，仍然可以继续原计划。
		if useStart && len(keys) == originalLength {
			return nil
		}
	}
	if len(keys) == 0 || slices.Equal(keys, p.Words) {
		return nil
	}
	data, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	first := p.FirstN
	if word := deck.Get(keys[0]); word != nil {
		first = word.N
	}
	_, err = tx.ExecContext(ctx, `UPDATE plans SET words = ?, first_n = ? WHERE id = ? AND user_id = ?`, string(data), first, p.ID, user)
	return err
}
