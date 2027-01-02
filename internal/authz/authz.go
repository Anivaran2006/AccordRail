// Package authz defines organization-scoped authorization context primitives,
// membership-resolution contracts, and fail-closed policy evaluation interfaces.
//
// It is intentionally identity-provider independent and performs no I/O. An
// AuthContext can only be sealed as trusted by ResolveContext after verifying
// an active actor, active organization, and active membership through a
// MembershipResolver. Untrusted client headers (such as a raw X-Organization-ID
// value) must never be used as authorization.
//
// Expected handler and repository consumption flow:
//  1. Authenticate the caller in transport middleware to obtain an Actor.
//  2. Extract the requested organization ID as an untrusted claim and call
//     ResolveContext(r.Context(), resolver, actor, requestedOrgID).
//  3. Attach the resulting sealed AuthContext via WithAuthContext.
//  4. In application handlers, retrieve it with FromContext (fail closed on
//     error) and call policy.Authorize(ctx, authCtx, permission, resource).
//  5. Pass authCtx.OrganizationID() explicitly to tenant-scoped repository
//     queries; never trust an unverified organization ID from request payloads
//     or headers.
//  6. Record audit events with authCtx.Actor().ID and authCtx.OrganizationID().
package authz

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Typed sentinel errors returned by this package. Match with errors.Is.
var (
	ErrMissingContext          = errors.New("authz: missing authorization context")
	ErrUnverifiedContext       = errors.New("authz: authorization context was not verified via membership resolution")
	ErrUntrustedOrgHeader      = errors.New("authz: raw organization header cannot be trusted without membership resolution")
	ErrInvalidActor            = errors.New("authz: invalid actor")
	ErrInactiveActor           = errors.New("authz: actor is not active")
	ErrInvalidOrganization     = errors.New("authz: invalid organization")
	ErrInactiveOrganization    = errors.New("authz: organization is not active")
	ErrMembershipNotFound      = errors.New("authz: organization membership not found")
	ErrInactiveMembership      = errors.New("authz: organization membership is not active")
	ErrMembershipMismatch      = errors.New("authz: resolved membership does not match actor or organization")
	ErrInvalidPermission       = errors.New("authz: invalid permission")
	ErrInvalidResource         = errors.New("authz: invalid resource")
	ErrCrossOrganizationAccess = errors.New("authz: cross-organization access denied")
	ErrPermissionDenied        = errors.New("authz: permission denied")
)

// OrgStatus represents the lifecycle state of an organization.
type OrgStatus string

const (
	OrgActive    OrgStatus = "active"
	OrgSuspended OrgStatus = "suspended"
	OrgArchived  OrgStatus = "archived"
)

// MembershipStatus represents the lifecycle state of an actor's membership in
// an organization.
type MembershipStatus string

const (
	MembershipActive    MembershipStatus = "active"
	MembershipInactive  MembershipStatus = "inactive"
	MembershipSuspended MembershipStatus = "suspended"
	MembershipRemoved   MembershipStatus = "removed"
)

// Role identifies an organization-scoped role. Exact role policy is configured
// by the caller via Policy / NewDefaultPolicy.
type Role string

// Permission identifies a discrete action checked by a Policy.
type Permission string

// Actor represents an authenticated identity independent of any specific
// identity provider or transport mechanism.
type Actor struct {
	ID      string
	Subject string
	Active  bool
}

// Organization represents a tenant boundary.
type Organization struct {
	ID     string
	Status OrgStatus
}

// Membership links an Actor to an Organization with a Role, lifecycle status,
// and optional direct permissions.
type Membership struct {
	ID             string
	ActorID        string
	OrganizationID string
	Role           Role
	Status         MembershipStatus
	permissions    []Permission
}

// NewMembership constructs a Membership with a defensive copy of permissions.
func NewMembership(
	id, actorID, organizationID string,
	role Role,
	status MembershipStatus,
	permissions []Permission,
) Membership {
	var copied []Permission
	if len(permissions) > 0 {
		copied = make([]Permission, len(permissions))
		for i, p := range permissions {
			copied[i] = Permission(strings.TrimSpace(string(p)))
		}
	}
	return Membership{
		ID:             strings.TrimSpace(id),
		ActorID:        strings.TrimSpace(actorID),
		OrganizationID: strings.TrimSpace(organizationID),
		Role:           Role(strings.TrimSpace(string(role))),
		Status:         status,
		permissions:    copied,
	}
}

// Permissions returns a defensive copy of the membership's direct permissions.
func (m Membership) Permissions() []Permission {
	return slices.Clone(m.permissions)
}

// Resource describes the target of an organization-scoped operation. A
// counterparty relationship alone never grants access; cross-organization
// access requires explicit inclusion in SharedWithOrgIDs.
type Resource struct {
	Type             string
	ID               string
	OwnerOrgID       string
	SharedWithOrgIDs []string
}

// MembershipResolver resolves an actor's membership within a requested
// organization. Implementations must return ErrMembershipNotFound when no
// membership exists.
type MembershipResolver interface {
	Resolve(ctx context.Context, actorID, organizationID string) (Organization, Membership, error)
}

// Policy evaluates whether a verified AuthContext may perform permission on
// resource.
type Policy interface {
	Authorize(ctx context.Context, authCtx AuthContext, permission Permission, resource Resource) error
}

// AuthContext holds a verified actor, organization, and membership snapshot.
// Because verified is unexported, external callers cannot forge a trusted
// AuthContext from raw headers or struct literals.
type AuthContext struct {
	verified     bool
	actor        Actor
	organization Organization
	membership   Membership
}

// Actor returns the verified actor snapshot.
func (a AuthContext) Actor() Actor { return a.actor }

// Organization returns the verified organization snapshot.
func (a AuthContext) Organization() Organization { return a.organization }

// OrganizationID returns the verified tenant organization identifier.
func (a AuthContext) OrganizationID() string { return a.organization.ID }

// Membership returns a defensive copy of the verified membership snapshot.
func (a AuthContext) Membership() Membership {
	copied := a.membership
	copied.permissions = slices.Clone(a.membership.permissions)
	return copied
}

// IsVerified reports whether this AuthContext was sealed by ResolveContext.
func (a AuthContext) IsVerified() bool { return a.verified }

func (a AuthContext) validate() error {
	if !a.verified {
		return ErrUnverifiedContext
	}
	if strings.TrimSpace(a.actor.ID) == "" {
		return ErrInvalidActor
	}
	if !a.actor.Active {
		return ErrInactiveActor
	}
	if strings.TrimSpace(a.organization.ID) == "" {
		return ErrInvalidOrganization
	}
	if a.organization.Status != OrgActive {
		return fmt.Errorf("%w: %s", ErrInactiveOrganization, a.organization.Status)
	}
	if strings.TrimSpace(a.membership.ID) == "" {
		return ErrMembershipNotFound
	}
	if a.membership.Status != MembershipActive {
		return fmt.Errorf("%w: %s", ErrInactiveMembership, a.membership.Status)
	}
	if a.membership.ActorID != a.actor.ID || a.membership.OrganizationID != a.organization.ID {
		return ErrMembershipMismatch
	}
	return nil
}

// ResolveContext validates the actor and requested organization ID, resolves
// membership through resolver, verifies active status and exact ID bindings,
// and returns a sealed AuthContext.
func ResolveContext(
	ctx context.Context,
	resolver MembershipResolver,
	actor Actor,
	requestedOrgID string,
) (AuthContext, error) {
	if ctx == nil {
		return AuthContext{}, ErrMissingContext
	}
	if resolver == nil {
		return AuthContext{}, fmt.Errorf("%w: nil membership resolver", ErrMissingContext)
	}

	actor.ID = strings.TrimSpace(actor.ID)
	actor.Subject = strings.TrimSpace(actor.Subject)
	if actor.ID == "" {
		return AuthContext{}, ErrInvalidActor
	}
	if !actor.Active {
		return AuthContext{}, ErrInactiveActor
	}

	orgID := strings.TrimSpace(requestedOrgID)
	if orgID == "" {
		return AuthContext{}, ErrInvalidOrganization
	}

	org, membership, err := resolver.Resolve(ctx, actor.ID, orgID)
	if err != nil {
		return AuthContext{}, err
	}

	org.ID = strings.TrimSpace(org.ID)
	if org.ID == "" || org.ID != orgID {
		return AuthContext{}, ErrMembershipMismatch
	}
	if org.Status != OrgActive {
		return AuthContext{}, fmt.Errorf("%w: %s", ErrInactiveOrganization, org.Status)
	}

	membership.ID = strings.TrimSpace(membership.ID)
	membership.ActorID = strings.TrimSpace(membership.ActorID)
	membership.OrganizationID = strings.TrimSpace(membership.OrganizationID)
	membership.Role = Role(strings.TrimSpace(string(membership.Role)))
	membership.permissions = slices.Clone(membership.permissions)

	if membership.ID == "" {
		return AuthContext{}, ErrMembershipNotFound
	}
	if membership.ActorID != actor.ID || membership.OrganizationID != org.ID {
		return AuthContext{}, ErrMembershipMismatch
	}
	if membership.Status != MembershipActive {
		return AuthContext{}, fmt.Errorf("%w: %s", ErrInactiveMembership, membership.Status)
	}

	return AuthContext{
		verified:     true,
		actor:        actor,
		organization: org,
		membership:   membership,
	}, nil
}

// RejectUntrustedOrgHeader always returns ErrUntrustedOrgHeader to make explicit
// that a raw tenant header value can never construct an authorized context.
func RejectUntrustedOrgHeader(_ string) error {
	return ErrUntrustedOrgHeader
}

type contextKey struct{}

// WithAuthContext attaches a verified AuthContext to ctx. It fails closed if
// ctx is nil or if authCtx was not sealed and validated via ResolveContext.
func WithAuthContext(ctx context.Context, authCtx AuthContext) (context.Context, error) {
	if ctx == nil {
		return nil, ErrMissingContext
	}
	if err := authCtx.validate(); err != nil {
		return nil, err
	}
	// Store an independent copy of the membership permissions slice.
	stored := authCtx
	stored.membership.permissions = slices.Clone(authCtx.membership.permissions)
	return context.WithValue(ctx, contextKey{}, stored), nil
}

// FromContext retrieves and re-validates a sealed AuthContext from ctx. It
// fails closed when absent or invalid.
func FromContext(ctx context.Context) (AuthContext, error) {
	if ctx == nil {
		return AuthContext{}, ErrMissingContext
	}
	authCtx, ok := ctx.Value(contextKey{}).(AuthContext)
	if !ok {
		return AuthContext{}, ErrMissingContext
	}
	if err := authCtx.validate(); err != nil {
		return AuthContext{}, err
	}
	authCtx.membership.permissions = slices.Clone(authCtx.membership.permissions)
	return authCtx, nil
}

// DefaultPolicy is a fail-closed Policy checking verified active context,
// tenant ownership or explicit sharing, and explicit membership/role grants.
type DefaultPolicy struct {
	rolePermissions map[Role][]Permission
}

// NewDefaultPolicy constructs a DefaultPolicy using a defensive copy of the
// provided role-to-permissions mapping. Nil or empty maps require explicit
// direct permissions on each Membership.
func NewDefaultPolicy(rolePermissions map[Role][]Permission) *DefaultPolicy {
	copied := make(map[Role][]Permission, len(rolePermissions))
	for role, perms := range rolePermissions {
		roleKey := Role(strings.TrimSpace(string(role)))
		norm := make([]Permission, len(perms))
		for i, p := range perms {
			norm[i] = Permission(strings.TrimSpace(string(p)))
		}
		copied[roleKey] = norm
	}
	return &DefaultPolicy{rolePermissions: copied}
}

// Authorize evaluates whether authCtx may perform permission on resource.
func (p *DefaultPolicy) Authorize(
	ctx context.Context,
	authCtx AuthContext,
	permission Permission,
	resource Resource,
) error {
	if ctx == nil {
		return ErrMissingContext
	}
	if err := authCtx.validate(); err != nil {
		return err
	}

	perm := Permission(strings.TrimSpace(string(permission)))
	if perm == "" {
		return ErrInvalidPermission
	}

	resType := strings.TrimSpace(resource.Type)
	resID := strings.TrimSpace(resource.ID)
	ownerOrgID := strings.TrimSpace(resource.OwnerOrgID)
	if resType == "" || resID == "" || ownerOrgID == "" {
		return ErrInvalidResource
	}

	activeOrgID := authCtx.organization.ID
	if ownerOrgID != activeOrgID && !containsTrimmed(resource.SharedWithOrgIDs, activeOrgID) {
		return fmt.Errorf("%w: org %q cannot access %s %q owned by %q",
			ErrCrossOrganizationAccess, activeOrgID, resType, resID, ownerOrgID)
	}

	if slices.Contains(authCtx.membership.permissions, perm) {
		return nil
	}
	if p != nil {
		if rolePerms, ok := p.rolePermissions[authCtx.membership.Role]; ok && slices.Contains(rolePerms, perm) {
			return nil
		}
	}
	return fmt.Errorf("%w: %q on %s %q", ErrPermissionDenied, perm, resType, resID)
}

func containsTrimmed(values []string, target string) bool {
	for _, v := range values {
		if strings.TrimSpace(v) == target {
			return true
		}
	}
	return false
}
