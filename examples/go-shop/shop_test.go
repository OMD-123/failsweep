package shop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Ordinary tests. None of them knows anything about failures.

func open(t *testing.T) Shop {
	t.Helper()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL is not set")
	}
	db, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	_, err = db.Exec(context.Background(), `
		CREATE TABLE IF NOT EXISTS charges_bad (username text, amount int);
		CREATE TABLE IF NOT EXISTS charges_good (key text PRIMARY KEY, username text, amount int);
		CREATE TABLE IF NOT EXISTS audit_bad (what text);
		CREATE TABLE IF NOT EXISTS audit_good (what text);
		CREATE TABLE IF NOT EXISTS imports_bad (name text);
		CREATE TABLE IF NOT EXISTS moves (item text, step text);
		CREATE TABLE IF NOT EXISTS stock (item text PRIMARY KEY, n int);
		CREATE TABLE IF NOT EXISTS discounts (username text, percent int);`)
	if err != nil {
		t.Fatal(err)
	}
	return Shop{db}
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func key() string { return fmt.Sprint(time.Now().UnixNano()) }

func TestChargeBad(t *testing.T)  { ok(t, open(t).ChargeBad(context.Background(), "om", 500)) }
func TestChargeGood(t *testing.T) { ok(t, open(t).ChargeGood(context.Background(), key(), "om", 500)) }
func TestAuditBad(t *testing.T)   { open(t).AuditBad(context.Background(), "login") }
func TestAuditGood(t *testing.T)  { ok(t, open(t).AuditGood(context.Background(), "login")) }
func TestImportBad(t *testing.T) {
	ok(t, open(t).ImportBad(context.Background(), []string{"a", "b", "c"}))
}
func TestMoveGood(t *testing.T)  { ok(t, open(t).MoveGood(context.Background(), "pen")) }
func TestStockBad(t *testing.T)  { ok(t, open(t).StockBad("pen")) }
func TestStockGood(t *testing.T) { ok(t, open(t).StockGood("pen")) }
func TestDiscountBad(t *testing.T) {
	if d := open(t).DiscountBad(context.Background(), "nobody"); d != 0 {
		t.Fatal(d)
	}
}
func TestDiscountGood(t *testing.T) {
	d, err := open(t).DiscountGood(context.Background(), "nobody")
	ok(t, err)
	if d != 0 {
		t.Fatal(d)
	}
}
func TestNameFreeBad(t *testing.T)  { ok(t, open(t).NameFreeBad(context.Background(), key())) }
func TestNameFreeGood(t *testing.T) { ok(t, open(t).NameFreeGood(context.Background(), key())) }

func TestChargeGoodSameKey(t *testing.T) {
	ctx, s, k := context.Background(), open(t), key()
	ok(t, s.ChargeGood(ctx, k, "om", 500))
	ok(t, s.ChargeGood(ctx, k, "om", 500))
	if err := s.ChargeGood(ctx, k, "om", 900); !errors.Is(err, ErrKeyUsed) {
		t.Fatalf("other amount: %v", err)
	}
	if err := s.ChargeGood(ctx, k, "eve", 500); !errors.Is(err, ErrKeyUsed) {
		t.Fatalf("other user: %v", err)
	}
}
