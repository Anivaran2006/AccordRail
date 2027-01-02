package authz_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Raizeo/AccordRail/internal/authz"
)

type stubResolver struct {
	org        authz.Organization
	membership authz.Membership
	err        error
	called     bool
	gotActor   string
	gotOrg     string
}

func (s *stubResolver) Resolve(_ context.Context, actorID, organizationID string) (authz.Organization, authz.Membership, error) {
	s.called = true
	s.gotActor = actorID
	s.gotOrg = organizationID
	if s.err != nil {
		return authz.Organization{}, authz.Membership{}, s.err
	}
	return s.org, s.membership, nil
}

const (
	roleApprover authz.Role = "approver"
	roleViewer   authz.Role = "viewer"

	permAgreementRead  authz.Permission = "agreement:read"
	permSettlementAppr authz.Permission = "settlement:approve"
)

func activeActor() authz.Actor {
	return authz.Actor{ID: "actor-1", Subject: "oidc|sub-1", Active: true}
}

func activeOrg(id string) authz.Organization {
	return authz.Organization{ID: id, Status: authz.OrgActive}
}

func activeMembership(actorID, orgID string, role authz.Role, perms ...authz.Permission) authz.Membership {
	return authz.NewMembership("mem-1", actorID, orgID, role, authz.MembershipActive, perms)
}

func TestResolveContext_ValidAndRoundTrip(t *testing.T) {
	perms := []authz.Permission{permAgreementRead}
	resolver := &stubResolver{
		org:        activeOrg("org-a"),
		membership: authz.NewMembership("mem-1", "actor-1", "org-a", roleViewer, authz.MembershipActive, perms),
	}

	authCtx, err := authz.ResolveContext(context.Background(), resolver, activeActor(), " org-a ")
	if err != nil {
		t.Fatalf("ResolveContext: %v", err)
	}
	if !resolver.called || resolver.gotActor != "actor-1" || resolver.gotOrg != "org-a" {
		t.Fatalf("unexpected resolver invocation: called=%v actor=%q org=%q", resolver.called, resolver.gotActor, resolver.gotOrg)
	}
	if !authCtx.IsVerified() || authCtx.OrganizationID() != "org-a" {
		t.Fatalf("unexpected AuthContext: verified=%v org=%q", authCtx.IsVerified(), authCtx.OrganizationID())
	}

	// Mutate caller slice and returned getter slice to verify defensive copies.
	perms[0] = "tampered"
	memCopy := authCtx.Membership()
	gotPerms := memCopy.Permissions()
	gotPerms[0] = "mutated"
	if authCtx.Membership().Permissions()[0] != permAgreementRead {
		t.Fatalf("permissions slice leaked mutability: %v", authCtx.Membership().Permissions())
	}

	ctx, err := authz.WithAuthContext(context.Background(), authCtx)
	if err != nil {
		t.Fatalf("WithAuthContext: %v", err)
	}
	loaded, err := authz.FromContext(ctx)
	if err != nil {
		t.Fatalf("FromContext: %v", err)
	}
	if loaded.Actor().ID != "actor-1" || loaded.OrganizationID() != "org-a" || loaded.Membership().ID != "mem-1" {
		t.Fatalf("unexpected loaded context: %+v", loaded)
	}
}

func TestResolveContext_DenialCases(t *testing.T) {
	tests := []struct {
		name     string
		actor    authz.Actor
		orgID    string
		resolver authz.MembershipResolver
		wantErr  error
	}{
		{
			name:     "nil resolver",
			actor:    activeActor(),
			orgID:    "org-a",
			resolver: nil,
			wantErr:  authz.ErrMissingContext,
		},
		{
			name:     "missing actor id",
			actor:    authz.Actor{Active: true},
			orgID:    "org-a",
			resolver: &stubResolver{},
			wantErr:  authz.ErrInvalidActor,
		},
		{
			name:     "inactive actor",
			actor:    authz.Actor{ID: "actor-1", Active: false},
			orgID:    "org-a",
			resolver: &stubResolver{},
			wantErr:  authz.ErrInactiveActor,
		},
		{
			name:     "blank organization id",
			actor:    activeActor(),
			orgID:    "   ",
			resolver: &stubResolver{},
			wantErr:  authz.ErrInvalidOrganization,
		},
		{
			name:     "membership not found",
			actor:    activeActor(),
			orgID:    "org-a",
			resolver: &stubResolver{err: authz.ErrMembershipNotFound},
			wantErr:  authz.ErrMembershipNotFound,
		},
		{
			name:  "suspended organization",
			actor: activeActor(),
			orgID: "org-a",
			resolver: &stubResolver{
				org:        authz.Organization{ID: "org-a", Status: authz.OrgSuspended},
				membership: activeMembership("actor-1", "org-a", roleViewer),
			},
			wantErr: authz.ErrInactiveOrganization,
		},
		{
			name:  "archived organization",
			actor: activeActor(),
			orgID: "org-a",
			resolver: &stubResolver{
				org:        authz.Organization{ID: "org-a", Status: authz.OrgArchived},
				membership: activeMembership("actor-1", "org-a", roleViewer),
			},
			wantErr: authz.ErrInactiveOrganization,
		},
		{
			name:  "inactive membership",
			actor: activeActor(),
			orgID: "org-a",
			resolver: &stubResolver{
				org:        activeOrg("org-a"),
				membership: authz.NewMembership("mem-1", "actor-1", "org-a", roleViewer, authz.MembershipInactive, nil),
			},
			wantErr: authz.ErrInactiveMembership,
		},
		{
			name:  "removed membership",
			actor: activeActor(),
			orgID: "org-a",
			resolver: &stubResolver{
				org:        activeOrg("org-a"),
				membership: authz.NewMembership("mem-1", "actor-1", "org-a", roleViewer, authz.MembershipRemoved, nil),
			},
			wantErr: authz.ErrInactiveMembership,
		},
		{
			name:  "mismatched organization id from resolver",
			actor: activeActor(),
			orgID: "org-a",
			resolver: &stubResolver{
				org:        activeOrg("org-b"),
				membership: activeMembership("actor-1", "org-b", roleViewer),
			},
			wantErr: authz.ErrMembershipMismatch,
		},
		{
			name:  "mismatched actor id on membership",
			actor: activeActor(),
			orgID: "org-a",
			resolver: &stubResolver{
				org:        activeOrg("org-a"),
				membership: activeMembership("actor-other", "org-a", roleViewer),
			},
			wantErr: authz.ErrMembershipMismatch,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := authz.ResolveContext(context.Background(), tc.resolver, tc.actor, tc.orgID)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("expected error %v, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestUntrustedHeaderAndUnverifiedContextRejected(t *testing.T) {
	if err := authz.RejectUntrustedOrgHeader("org-spoofed"); !errors.Is(err, authz.ErrUntrustedOrgHeader) {
		t.Fatalf("expected ErrUntrustedOrgHeader, got %v", err)
	}

	// A zero/forged AuthContext literal cannot be attached or authorized.
	var forged authz.AuthContext
	if forged.IsVerified() {
		t.Fatalf("zero AuthContext must not be verified")
	}
	if _, err := authz.WithAuthContext(context.Background(), forged); !errors.Is(err, authz.ErrUnverifiedContext) {
		t.Fatalf("expected ErrUnverifiedContext from WithAuthContext, got %v", err)
	}
	if _, err := authz.FromContext(context.Background()); !errors.Is(err, authz.ErrMissingContext) {
		t.Fatalf("expected ErrMissingContext from empty context, got %v", err)
	}

	policy := authz.NewDefaultPolicy(map[authz.Role][]authz.Permission{
		roleApprover: {permSettlementAppr},
	})
	err := policy.Authorize(context.Background(), forged, permSettlementAppr, authz.Resource{
		Type:       "settlement",
		ID:         "stl-1",
		OwnerOrgID: "org-a",
	})
	if !errors.Is(err, authz.ErrUnverifiedContext) {
		t.Fatalf("expected ErrUnverifiedContext from Policy.Authorize, got %v", err)
	}
}

func TestDefaultPolicy_AuthorizationAndTenantIsolation(t *testing.T) {
	rolePerms := map[authz.Role][]authz.Permission{
		roleApprover: {permSettlementAppr},
		roleViewer:   {permAgreementRead},
	}
	policy := authz.NewDefaultPolicy(rolePerms)
	// Mutating caller map after construction must not alter policy.
	rolePerms[roleViewer] = append(rolePerms[roleViewer], permSettlementAppr)

	resolverA := &stubResolver{
		org:        activeOrg("org-a"),
		membership: activeMembership("actor-1", "org-a", roleViewer),
	}
	authCtxViewer, err := authz.ResolveContext(context.Background(), resolverA, activeActor(), "org-a")
	if err != nil {
		t.Fatalf("ResolveContext viewer: %v", err)
	}

	// Same-org read allowed by role.
	if err := policy.Authorize(context.Background(), authCtxViewer, permAgreementRead, authz.Resource{
		Type:       "agreement",
		ID:         "agr-1",
		OwnerOrgID: "org-a",
	}); err != nil {
		t.Fatalf("expected same-org read allowed, got %v", err)
	}

	// Unauthorized permission denied (and caller map mutation had no effect).
	if err := policy.Authorize(context.Background(), authCtxViewer, permSettlementAppr, authz.Resource{
		Type:       "settlement",
		ID:         "stl-1",
		OwnerOrgID: "org-a",
	}); !errors.Is(err, authz.ErrPermissionDenied) {
		t.Fatalf("expected ErrPermissionDenied, got %v", err)
	}

	// Cross-org access denied when not explicitly shared.
	if err := policy.Authorize(context.Background(), authCtxViewer, permAgreementRead, authz.Resource{
		Type:       "agreement",
		ID:         "agr-2",
		OwnerOrgID: "org-b",
	}); !errors.Is(err, authz.ErrCrossOrganizationAccess) {
		t.Fatalf("expected ErrCrossOrganizationAccess, got %v", err)
	}

	// Cross-org access allowed only with explicit sharing entry.
	if err := policy.Authorize(context.Background(), authCtxViewer, permAgreementRead, authz.Resource{
		Type:             "agreement",
		ID:               "agr-2",
		OwnerOrgID:       "org-b",
		SharedWithOrgIDs: []string{"org-a"},
	}); err != nil {
		t.Fatalf("expected shared cross-org read allowed, got %v", err)
	}

	// Direct permission grant on membership works even with nil policy role map.
	nilRolePolicy := authz.NewDefaultPolicy(nil)
	resolverDirect := &stubResolver{
		org:        activeOrg("org-a"),
		membership: activeMembership("actor-1", "org-a", roleViewer, permSettlementAppr),
	}
	authCtxDirect, err := authz.ResolveContext(context.Background(), resolverDirect, activeActor(), "org-a")
	if err != nil {
		t.Fatalf("ResolveContext direct: %v", err)
	}
	if err := nilRolePolicy.Authorize(context.Background(), authCtxDirect, permSettlementAppr, authz.Resource{
		Type:       "settlement",
		ID:         "stl-1",
		OwnerOrgID: "org-a",
	}); err != nil {
		t.Fatalf("expected direct permission allowed, got %v", err)
	}

	// Membership removal invalidates subsequent ResolveContext calls.
	resolverRemoved := &stubResolver{
		org:        activeOrg("org-a"),
		membership: authz.NewMembership("mem-1", "actor-1", "org-a", roleViewer, authz.MembershipRemoved, []authz.Permission{permAgreementRead}),
	}
	if _, err := authz.ResolveContext(context.Background(), resolverRemoved, activeActor(), "org-a"); !errors.Is(err, authz.ErrInactiveMembership) {
		t.Fatalf("expected ErrInactiveMembership after removal, got %v", err)
	}

	// Invalid permission and incomplete resource fail closed.
	if err := policy.Authorize(context.Background(), authCtxViewer, " ", authz.Resource{
		Type: "agreement", ID: "agr-1", OwnerOrgID: "org-a",
	}); !errors.Is(err, authz.ErrInvalidPermission) {
		t.Fatalf("expected ErrInvalidPermission, got %v", err)
	}
	if err := policy.Authorize(context.Background(), authCtxViewer, permAgreementRead, authz.Resource{
		Type: "agreement", ID: "agr-1",
	}); !errors.Is(err, authz.ErrInvalidResource) {
		t.Fatalf("expected ErrInvalidResource, got %v", err)
	}
}
