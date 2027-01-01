// Package shop is a small shop with ordinary mistakes put in on purpose,
// next to a correct version of each function.
package shop

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Shop struct{ DB *pgxpool.Pool }

func isAnswer(err error) bool { var pe *pgconn.PgError; return errors.As(err, &pe) }

func (s Shop) charge(ctx context.Context, sql string, args ...any) error {
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, sql, args...)
		return err
	})
}

// ChargeBad tries again after a lost connection, although the first try may
// have been saved. PLANTED MISTAKE: double charge.
func (s Shop) ChargeBad(ctx context.Context, user string, amount int) error {
	const q = `INSERT INTO charges_bad (username, amount) VALUES ($1, $2)`
	err := s.charge(ctx, q, user, amount)
	if err != nil && !isAnswer(err) {
		err = s.charge(ctx, q, user, amount)
	}
	return err
}

// ErrKeyUsed means that the key belongs to a charge with another user or amount.
var ErrKeyUsed = errors.New("key already used for another charge")

// ChargeGood also tries again, but a key makes the second try harmless.
func (s Shop) ChargeGood(ctx context.Context, key, user string, amount int) error {
	err := s.chargeOnce(ctx, key, user, amount)
	if err != nil && !errors.Is(err, ErrKeyUsed) {
		err = s.chargeOnce(ctx, key, user, amount)
	}
	return err
}

// chargeOnce saves a charge unless its key is there already. DO NOTHING gives
// no error, so it then looks whether the saved charge is really the same one.
func (s Shop) chargeOnce(ctx context.Context, key, user string, amount int) error {
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		const add = `INSERT INTO charges_good (key, username, amount) VALUES ($1, $2, $3) ON CONFLICT (key) DO NOTHING`
		tag, err := tx.Exec(ctx, add, key, user, amount)
		if err != nil || tag.RowsAffected() == 1 {
			return err
		}
		var savedUser string
		var savedAmount int
		const look = `SELECT username, amount FROM charges_good WHERE key = $1`
		if err := tx.QueryRow(ctx, look, key).Scan(&savedUser, &savedAmount); err != nil {
			return err
		}
		if savedUser != user || savedAmount != amount {
			return ErrKeyUsed
		}
		return nil
	})
}

// AuditBad throws the error away. PLANTED MISTAKE: lost record.
func (s Shop) AuditBad(ctx context.Context, what string) {
	_, _ = s.DB.Exec(ctx, `INSERT INTO audit_bad (what) VALUES ($1)`, what)
}

// AuditGood reports the error.
func (s Shop) AuditGood(ctx context.Context, what string) error {
	_, err := s.DB.Exec(ctx, `INSERT INTO audit_good (what) VALUES ($1)`, what)
	return err
}

// StockBad waits for ever. PLANTED MISTAKE: no time limit.
func (s Shop) StockBad(item string) error {
	_, err := s.DB.Exec(context.Background(), `UPDATE stock SET n = n - 1 WHERE item = $1`, item)
	return err
}

// StockGood gives up after a second.
func (s Shop) StockGood(item string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := s.DB.Exec(ctx, `UPDATE stock SET n = n - 1 WHERE item = $1 AND n > 0`, item)
	return err
}

// DiscountBad treats every error as "no discount". PLANTED MISTAKE: ignored error.
func (s Shop) DiscountBad(ctx context.Context, user string) int {
	var d int
	if err := s.DB.QueryRow(ctx, `SELECT percent FROM discounts WHERE username = $1`, user).Scan(&d); err != nil {
		return 0
	}
	return d
}

// DiscountGood only treats "no such row" as no discount.
func (s Shop) DiscountGood(ctx context.Context, user string) (int, error) {
	var d int
	err := s.DB.QueryRow(ctx, `SELECT percent AS p FROM discounts WHERE username = $1`, user).Scan(&d)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return d, err
}

// ImportBad sends many rows at once and tries again after a lost connection.
// PLANTED MISTAKE: everything is imported twice.
func (s Shop) ImportBad(ctx context.Context, names []string) error {
	load := func() error {
		_, err := s.DB.CopyFrom(ctx, pgx.Identifier{"imports_bad"}, []string{"name"},
			pgx.CopyFromSlice(len(names), func(i int) ([]any, error) { return []any{names[i]}, nil }))
		return err
	}
	err := load()
	if err != nil && !isAnswer(err) {
		err = load()
	}
	return err
}

// MoveGood sends two writes together. Postgres saves both or none.
func (s Shop) MoveGood(ctx context.Context, item string) error {
	b := &pgx.Batch{}
	b.Queue("INSERT INTO moves (item, step) VALUES ($1, 'out')", item)
	b.Queue("INSERT INTO moves (step, item) VALUES ('in', $1)", item)
	return s.DB.SendBatch(ctx, b).Close()
}

// NameFreeBad says "taken" when the database fails.
func (s Shop) NameFreeBad(ctx context.Context, name string) error {
	var one int
	err := s.DB.QueryRow(ctx, "SELECT 1 FROM stock WHERE item = $1 AND n > -1", name).Scan(&one)
	if !errors.Is(err, pgx.ErrNoRows) {
		return errors.New("name already taken")
	}
	return nil
}

// NameFreeGood tells the two cases apart.
func (s Shop) NameFreeGood(ctx context.Context, name string) error {
	var one int
	err := s.DB.QueryRow(ctx, "SELECT 1 FROM stock WHERE n > -2 AND item = $1", name).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check name: %w", err)
	}
	return errors.New("name already taken")
}
