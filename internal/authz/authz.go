// Package authz is the authorization policy of TANZIL GEO SENTINEL.
//
// It answers one question: may this principal perform this permission on
// this resource? It does not authenticate anyone and does not know about
// passwords, tokens or sessions; the identity layer supplies a Principal.
//
// Rules:
//   - Deny by default. Unknown roles, invalid assignments and invalid
//     resources never grant anything.
//   - Every role is tied to one scope kind (see allowedScope), so a farmer
//     or station admin can never hold a global assignment.
//   - Permissions listed in globalOnly can only be exercised on the global
//     scope, never on a single station.
//
// The role-to-permission matrix in this file is a PROPOSAL awaiting owner
// approval.
package authz

import (
	"fmt"
	"slices"
	"strings"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// Role is a named set of permissions.
type Role string

// Roles.
const (
	RolePlatformAdmin Role = "platform_admin"
	RoleStationAdmin  Role = "station_admin"
	RoleFarmer        Role = "farmer"
	RoleDeveloper     Role = "developer"
)

// Permission is a single capability, written as "resource:action".
type Permission string

// Station and telemetry permissions.
const PermStationRead Permission = "station:read"
const PermConfigWrite Permission = "config:write"
const PermTelemetryRead Permission = "telemetry:read"
const PermTelemetryReadSimulated Permission = "telemetry:read_simulated"
const PermAlertRead Permission = "alert:read"
const PermAlertAck Permission = "alert:ack"
const PermAdvisoryRead Permission = "advisory:read"
const PermCommandIssue Permission = "command:issue"
const PermMaintenanceWrite Permission = "maintenance:write"
const PermDiagnosticsRead Permission = "diagnostics:read"
const PermExportRun Permission = "export:run"

// Access-management and platform permissions.
const PermFarmerGrant Permission = "farmer:grant"
const PermUserManage Permission = "user:manage"
const PermStationAdminInvite Permission = "user:invite_station_admin"
const PermAuditRead Permission = "audit:read"
const PermFirmwareManage Permission = "firmware:manage"
const PermSimulatorRun Permission = "simulator:run"
const PermStationManage Permission = "station:manage"
const PermDeviceManage Permission = "device:manage"

var allPermissions = []Permission{
	PermStationRead,
	PermConfigWrite,
	PermTelemetryRead,
	PermTelemetryReadSimulated,
	PermAlertRead,
	PermAlertAck,
	PermAdvisoryRead,
	PermCommandIssue,
	PermMaintenanceWrite,
	PermDiagnosticsRead,
	PermExportRun,
	PermFarmerGrant,
	PermUserManage,
	PermStationAdminInvite,
	PermAuditRead,
	PermFirmwareManage,
	PermSimulatorRun,
	PermStationManage,
	PermDeviceManage,
}

// AllPermissions returns every defined permission.
func AllPermissions() []Permission {
	return slices.Clone(allPermissions)
}

type permSet map[Permission]struct{}

func newSet(perms ...Permission) permSet {
	s := make(permSet, len(perms))
	for _, p := range perms {
		s[p] = struct{}{}
	}
	return s
}

var platformAdminPerms = newSet(allPermissions...)

var stationAdminPerms = newSet(
	PermStationRead,
	PermConfigWrite,
	PermTelemetryRead,
	PermAlertRead,
	PermAlertAck,
	PermAdvisoryRead,
	PermCommandIssue,
	PermMaintenanceWrite,
	PermDiagnosticsRead,
	PermFarmerGrant,
	PermExportRun,
)

var farmerPerms = newSet(
	PermStationRead,
	PermTelemetryRead,
	PermAlertRead,
	PermAdvisoryRead,
)

var developerPerms = newSet(
	PermTelemetryReadSimulated,
	PermDiagnosticsRead,
	PermSimulatorRun,
)

func permissionsOf(r Role) permSet {
	switch r {
	case RolePlatformAdmin:
		return platformAdminPerms
	case RoleStationAdmin:
		return stationAdminPerms
	case RoleFarmer:
		return farmerPerms
	case RoleDeveloper:
		return developerPerms
	default:
		return nil
	}
}

// globalOnly reports whether perm may only be used on the global scope.
func globalOnly(perm Permission) bool {
	switch perm {
		case PermUserManage, PermStationAdminInvite, PermAuditRead, PermFirmwareManage, PermSimulatorRun, PermStationManage, PermDeviceManage:
		return true
	default:
		return false
	}
}

// ScopeKind says whether a scope covers the whole platform or one station.
// The zero value is invalid on purpose so that an unset scope never grants
// global access.
type ScopeKind uint8

// Scope kinds.
const (
	ScopeInvalid ScopeKind = iota
	ScopeGlobal
	ScopeStation
)

// String returns a stable name for the scope kind.
func (k ScopeKind) String() string {
	switch k {
	case ScopeGlobal:
		return "global"
	case ScopeStation:
		return "station"
	default:
		return "invalid"
	}
}

// Scope identifies where a role applies or which resource is being accessed.
type Scope struct {
	Kind      ScopeKind
	StationID string
}

// Global returns the platform-wide scope.
func Global() Scope { return Scope{Kind: ScopeGlobal} }

// Station returns the scope of a single station.
func Station(id string) Scope { return Scope{Kind: ScopeStation, StationID: id} }

func validScope(s Scope) bool {
	switch s.Kind {
	case ScopeGlobal:
		return s.StationID == ""
	case ScopeStation:
		return strings.TrimSpace(s.StationID) != ""
	default:
		return false
	}
}

// allowedScope returns the only scope kind a role may be assigned with.
func allowedScope(r Role) (ScopeKind, bool) {
	switch r {
	case RolePlatformAdmin, RoleDeveloper:
		return ScopeGlobal, true
	case RoleStationAdmin, RoleFarmer:
		return ScopeStation, true
	default:
		return ScopeInvalid, false
	}
}

// Assignment grants a role within a scope.
type Assignment struct {
	Role  Role
	Scope Scope
}

// Validate reports whether the assignment is well formed.
func (a Assignment) Validate() error {
	want, ok := allowedScope(a.Role)
	if !ok {
		return apperr.New(apperr.KindInvalid, "authz_role_unknown",
			fmt.Sprintf("unknown role %q", a.Role))
	}
	if a.Scope.Kind != want {
		return apperr.New(apperr.KindInvalid, "authz_scope_invalid",
			fmt.Sprintf("role %s must be assigned with %s scope", a.Role, want))
	}
	if !validScope(a.Scope) {
		return apperr.New(apperr.KindInvalid, "authz_scope_invalid",
			fmt.Sprintf("scope of role %s is malformed", a.Role))
	}
	return nil
}

// Principal is an authenticated subject together with its role assignments.
type Principal struct {
	ID          string
	Assignments []Assignment
}

// Can reports whether the principal holds perm on resource. Invalid
// assignments are ignored.
func (p Principal) Can(perm Permission, resource Scope) bool {
	if p.ID == "" || !validScope(resource) {
		return false
	}
	if globalOnly(perm) && resource.Kind != ScopeGlobal {
		return false
	}
	for _, a := range p.Assignments {
		if a.Validate() != nil {
			continue
		}
		if _, ok := permissionsOf(a.Role)[perm]; !ok {
			continue
		}
		if covers(a.Scope, resource) {
			return true
		}
	}
	return false
}

// Require returns nil when the principal holds perm on resource. Otherwise it
// returns an unauthenticated or permission-denied error. The error text never
// reveals which permission or resource was involved.
func (p Principal) Require(perm Permission, resource Scope) error {
	if p.ID == "" {
		return apperr.New(apperr.KindUnauthenticated, "unauthenticated", "authentication required")
	}
	if !p.Can(perm, resource) {
		return apperr.New(apperr.KindPermissionDenied, "permission_denied", "permission denied")
	}
	return nil
}

func covers(granted, resource Scope) bool {
	if granted.Kind == ScopeGlobal {
		return true
	}
	return resource.Kind == ScopeStation && resource.StationID == granted.StationID
}
