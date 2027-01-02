package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/Raizeo/AccordRail/internal/evidence"
)

func TestStoreArgumentValidation(t *testing.T) {
	ctx := context.Background()
	store := NewStore(nil)

	if _, err := store.Create(ctx, nil, evidence.Metadata{}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("Create(nil tx) error = %v, want ErrInvalidArgument", err)
	}
	if _, err := store.GetByID(ctx, "org-1", "ev-1"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("GetByID(nil pool) error = %v, want ErrInvalidArgument", err)
	}
	if _, err := store.ListByTransaction(ctx, "org-1", "tx-1", ListFilter{}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("ListByTransaction(nil pool) error = %v, want ErrInvalidArgument", err)
	}

	invalidStatus := evidence.VerificationStatus("bogus")
	if _, err := validateListFilter(ListFilter{Limit: -1}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("validateListFilter(-1) error = %v, want ErrInvalidArgument", err)
	}
	if _, err := validateListFilter(ListFilter{Limit: MaxListLimit + 1}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("validateListFilter(MaxListLimit+1) error = %v, want ErrInvalidArgument", err)
	}
	if _, err := validateListFilter(ListFilter{Status: &invalidStatus}); !errors.Is(err, evidence.ErrInvalidStatus) {
		t.Fatalf("validateListFilter(invalidStatus) error = %v, want ErrInvalidStatus", err)
	}
}
