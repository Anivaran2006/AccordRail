package idempotency

import (
	"errors"
	"strings"
	"testing"
)

func TestCanonicalizeJSONAndFingerprint(t *testing.T) {
	a := Fingerprint("POST", "/api/v1/settlements", []byte(`{ "b": 2, "a": { "y": true, "x": [1, 2] } }`))
	b := Fingerprint("post", "/api/v1/settlements", []byte(`{"a":{"x":[1,2],"y":true},"b":2}`))
	if a != b {
		t.Fatalf("expected identical fingerprint for equivalent JSON: %s != %s", a, b)
	}

	diffBody := Fingerprint("POST", "/api/v1/settlements", []byte(`{"a":{"x":[1,3],"y":true},"b":2}`))
	if a == diffBody {
		t.Fatalf("expected different fingerprint for changed body")
	}

	diffOp := Fingerprint("POST", "/api/v1/agreements", []byte(`{"a":{"x":[1,2],"y":true},"b":2}`))
	if a == diffOp {
		t.Fatalf("expected different fingerprint for changed operation")
	}

	diffMethod := Fingerprint("PUT", "/api/v1/settlements", []byte(`{"a":{"x":[1,2],"y":true},"b":2}`))
	if a == diffMethod {
		t.Fatalf("expected different fingerprint for changed method")
	}
}

func TestScopeValidation(t *testing.T) {
	valid := Scope{
		OrganizationID: "org_1",
		ActorID:        "actor_1",
		Operation:      "POST /api/v1/settlements",
		Key:            "key-123",
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid scope rejected: %v", err)
	}

	cases := []Scope{
		{OrganizationID: "", ActorID: "a", Operation: "op", Key: "k"},
		{OrganizationID: "o", ActorID: "", Operation: "op", Key: "k"},
		{OrganizationID: "o", ActorID: "a", Operation: "", Key: "k"},
		{OrganizationID: "o", ActorID: "a", Operation: "op", Key: ""},
		{OrganizationID: "o", ActorID: "a", Operation: "op", Key: strings.Repeat("k", MaxKeyLength+1)},
	}
	for i, tc := range cases {
		if err := tc.Validate(); !errors.Is(err, ErrInvalidScope) {
			t.Fatalf("case %d: expected ErrInvalidScope, got %v", i, err)
		}
	}
}
