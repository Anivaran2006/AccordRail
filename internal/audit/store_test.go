package audit

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestStoreHasNoMutationMethods(t *testing.T) {
	storeType := reflect.TypeOf(&Store{})
	forbidden := []string{"update", "delete", "remove", "mutate", "patch", "put", "upsert"}

	for i := 0; i < storeType.NumMethod(); i++ {
		name := strings.ToLower(storeType.Method(i).Name)
		for _, word := range forbidden {
			if strings.Contains(name, word) {
				t.Fatalf("Store exposes forbidden mutation method %q", storeType.Method(i).Name)
			}
		}
	}
}

func TestStoreArgumentValidation(t *testing.T) {
	ctx := context.Background()
	store := NewStore(nil)

	if _, err := store.Append(ctx, nil, Event{}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("Append(nil tx) error = %v, want ErrInvalidArgument", err)
	}
	if _, err := store.GetByID(ctx, "org-1", "aud-1"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("GetByID(nil pool) error = %v, want ErrInvalidArgument", err)
	}
	if _, err := store.ListByOrganization(ctx, "org-1", ListFilter{}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("ListByOrganization(nil pool) error = %v, want ErrInvalidArgument", err)
	}
	if _, err := store.ListByResource(ctx, "org-1", "agreement", "agr-1", ListFilter{}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("ListByResource(nil pool) error = %v, want ErrInvalidArgument", err)
	}

	since := time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	if _, err := validateListFilter(ListFilter{Limit: -1}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("validateListFilter(-1) error = %v, want ErrInvalidArgument", err)
	}
	if _, err := validateListFilter(ListFilter{Limit: MaxListLimit + 1}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("validateListFilter(MaxListLimit+1) error = %v, want ErrInvalidArgument", err)
	}
	if _, err := validateListFilter(ListFilter{Since: &since, Until: &until}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("validateListFilter(Since>Until) error = %v, want ErrInvalidArgument", err)
	}
	limit, err := validateListFilter(ListFilter{})
	if err != nil || limit != DefaultListLimit {
		t.Fatalf("validateListFilter(default) = (%d, %v), want (%d, nil)", limit, err, DefaultListLimit)
	}
}
