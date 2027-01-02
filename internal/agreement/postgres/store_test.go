package postgres

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/Raizeo/AccordRail/internal/agreement"
	"github.com/Raizeo/AccordRail/internal/platform/money"
)

func mustMoney(t *testing.T, minor int64, code string) money.Money {
	t.Helper()
	cur, err := money.ParseCurrency(code)
	if err != nil {
		t.Fatalf("ParseCurrency(%q): %v", code, err)
	}
	m, err := money.New(minor, cur)
	if err != nil {
		t.Fatalf("money.New(%d, %s): %v", minor, code, err)
	}
	return m
}

func TestLineItemsJSONRoundTripCrossExponent(t *testing.T) {
	deadline := time.Date(2027, 6, 15, 10, 30, 45, 123456789, time.UTC)

	for _, tc := range []struct {
		code   string
		amount int64
	}{
		{code: "JPY", amount: 15000},
		{code: "USD", amount: math.MaxInt64},
		{code: "KWD", amount: 12345},
	} {
		t.Run(tc.code, func(t *testing.T) {
			item1, err := agreement.NewLineItem("sku-1", "Primary widget", 10, "unit", mustMoney(t, tc.amount, tc.code), deadline)
			if err != nil {
				t.Fatalf("NewLineItem 1: %v", err)
			}
			item2, err := agreement.NewLineItem("sku-2", "Palletizing", 2, "pallet", mustMoney(t, 0, tc.code), time.Time{})
			if err != nil {
				t.Fatalf("NewLineItem 2: %v", err)
			}

			raw, err := encodeLineItems([]agreement.LineItem{item1, item2})
			if err != nil {
				t.Fatalf("encodeLineItems: %v", err)
			}
			decoded, err := decodeLineItems(raw)
			if err != nil {
				t.Fatalf("decodeLineItems: %v", err)
			}
			if len(decoded) != 2 {
				t.Fatalf("len = %d, want 2", len(decoded))
			}
			if decoded[0].LineID() != "sku-1" || decoded[0].Unit() != "unit" ||
				decoded[0].UnitPrice().Amount() != tc.amount ||
				decoded[0].UnitPrice().Currency().Code() != tc.code ||
				!decoded[0].DeliveryDeadline().Equal(deadline) ||
				decoded[0].DeliveryDeadline().Location() != time.UTC {
				t.Fatalf("unexpected decoded item 0: %+v", decoded[0])
			}
			if decoded[1].LineID() != "sku-2" || decoded[1].Unit() != "pallet" ||
				!decoded[1].DeliveryDeadline().IsZero() {
				t.Fatalf("unexpected decoded item 1: %+v", decoded[1])
			}
		})
	}
}

func TestDecodeLineItemsRejectsCorruptData(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{"invalid json", `{not-json`},
		{"non-integer amount", `[{"line_id":"a","description":"d","quantity":1,"unit":"u","amount_minor":"12.34","currency_code":"USD"}]`},
		{"unsupported currency", `[{"line_id":"a","description":"d","quantity":1,"unit":"u","amount_minor":"100","currency_code":"ZZZ"}]`},
		{"negative price", `[{"line_id":"a","description":"d","quantity":1,"unit":"u","amount_minor":"-1","currency_code":"USD"}]`},
		{"bad deadline", `[{"line_id":"a","description":"d","quantity":1,"unit":"u","amount_minor":"100","currency_code":"USD","delivery_deadline":"yesterday"}]`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeLineItems([]byte(tc.raw)); err == nil {
				t.Fatalf("decodeLineItems(%s) = nil, want error", tc.name)
			}
		})
	}
}

func TestStoreValidatesArgumentsBeforeDB(t *testing.T) {
	store := NewStore(nil)
	ctx := context.Background()

	if _, err := store.Create(ctx, nil, nil); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("Create(nil tx) error = %v, want ErrInvalidArgument", err)
	}
	if _, err := store.GetByID(ctx, " ", "agg-1"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("GetByID(blank org) error = %v, want ErrInvalidArgument", err)
	}
	if _, err := store.GetByID(ctx, "org-1", " "); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetByID(blank id) error = %v, want ErrNotFound", err)
	}
	if _, err := store.AppendVersion(ctx, nil, "agg-1", 1, agreement.VersionInput{}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("AppendVersion(nil tx) error = %v, want ErrInvalidArgument", err)
	}
	if _, err := store.UpdateStatus(ctx, nil, "agg-1", 1, agreement.StatusProposed); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("UpdateStatus(nil tx) error = %v, want ErrInvalidArgument", err)
	}
}
