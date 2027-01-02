package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Raizeo/AccordRail/internal/evidence"
)

func TestStoreValidatesArgumentsBeforeDB(t *testing.T) {
	store := NewStore(nil)
	ctx := context.Background()

	if _, err := store.RegisterQuarantined(ctx, nil, RegisterInput{}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("RegisterQuarantined(nil tx) err = %v, want ErrInvalidArgument", err)
	}
	if _, err := store.GetByID(ctx, " ", "ev-1"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("GetByID(blank org) err = %v, want ErrInvalidArgument", err)
	}
	if _, err := store.GetByID(ctx, "org-1", " "); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetByID(blank id) err = %v, want ErrNotFound", err)
	}
	if _, err := store.AuthorizeDownload(ctx, " ", "ev-1"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("AuthorizeDownload(blank org) err = %v, want ErrInvalidArgument", err)
	}
	if _, err := store.ClaimScanBatch(ctx, " ", time.Second, 1); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("ClaimScanBatch(blank worker) err = %v, want ErrInvalidArgument", err)
	}
	if _, err := store.ClaimScanBatch(ctx, "w-1", 0, 1); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("ClaimScanBatch(zero lease) err = %v, want ErrInvalidArgument", err)
	}
	if _, err := store.RecordScanOutcomeTx(ctx, nil, evidence.RecordScanRequest{}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("RecordScanOutcomeTx(nil tx) err = %v, want ErrInvalidArgument", err)
	}
	if _, err := store.ListScanHistory(ctx, " ", "ev-1"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("ListScanHistory(blank org) err = %v, want ErrInvalidArgument", err)
	}
	if _, err := store.ListScanHistory(ctx, "org-1", " "); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ListScanHistory(blank id) err = %v, want ErrNotFound", err)
	}
}

func TestValidateRegisterInput(t *testing.T) {
	valid := RegisterInput{
		ID:             "ev-1",
		OrganizationID: "org-1",
		Object: evidence.ObjectRef{
			Bucket:      "accordrail-evidence",
			Key:         "org-1/ev-1.pdf",
			ContentType: "Application/PDF",
			SizeBytes:   256,
			SHA256:      strings.ToUpper(strings.Repeat("a", 64)),
		},
		Filename:  "receipt.pdf",
		CreatedBy: "user-1",
	}

	got, err := validateRegisterInput(valid)
	if err != nil {
		t.Fatalf("validateRegisterInput() unexpected err: %v", err)
	}
	if got.MaxAttempts != defaultMaxScanAttempts {
		t.Fatalf("MaxAttempts = %d, want %d", got.MaxAttempts, defaultMaxScanAttempts)
	}
	if got.Object.ContentType != "application/pdf" || got.Object.SHA256 != strings.Repeat("a", 64) {
		t.Fatalf("expected lowercased normalized object metadata: %+v", got.Object)
	}

	cases := []struct {
		name string
		mut  func(*RegisterInput)
	}{
		{"blank id", func(i *RegisterInput) { i.ID = " " }},
		{"blank org", func(i *RegisterInput) { i.OrganizationID = "" }},
		{"blank bucket", func(i *RegisterInput) { i.Object.Bucket = "" }},
		{"blank key", func(i *RegisterInput) { i.Object.Key = "" }},
		{"blank content type", func(i *RegisterInput) { i.Object.ContentType = "" }},
		{"zero size", func(i *RegisterInput) { i.Object.SizeBytes = 0 }},
		{"invalid sha256", func(i *RegisterInput) { i.Object.SHA256 = "not-a-hash" }},
		{"blank filename", func(i *RegisterInput) { i.Filename = "" }},
		{"blank created_by", func(i *RegisterInput) { i.CreatedBy = "" }},
		{"negative max_attempts", func(i *RegisterInput) { i.MaxAttempts = -1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := valid
			tc.mut(&in)
			if _, err := validateRegisterInput(in); !errors.Is(err, ErrInvalidArgument) {
				t.Fatalf("validateRegisterInput() err = %v, want ErrInvalidArgument", err)
			}
		})
	}
}
