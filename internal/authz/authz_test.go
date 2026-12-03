package authz

import (
	"testing"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func principal(role Role, scope Scope) Principal {
	return Principal{ID: "u1", Assignments: []Assignment{{Role: role, Scope: scope}}}
}

func TestCan(t *testing.T) {
	admin := principal(RolePlatformAdmin, Global())
	stationAdmin := principal(RoleStationAdmin, Station("S1"))
	farmer := principal(RoleFarmer, Station("S1"))
	developer := principal(RoleDeveloper, Global())

	tests := []struct {
		name  string
		p     Principal
		perm  Permission
		scope Scope
		want  bool
	}{
		{"platform admin manages users", admin, PermUserManage, Global(), true},
		{"platform admin issues command on any station", admin, PermCommandIssue, Station("S9"), true},
		{"platform admin reads audit", admin, PermAuditRead, Global(), true},
		{"global-only permission on a station scope is denied", admin, PermUserManage, Station("S1"), false},

		{"station admin issues command on own station", stationAdmin, PermCommandIssue, Station("S1"), true},
		{"station admin denied on other station", stationAdmin, PermCommandIssue, Station("S2"), false},
		{"station admin cannot act on global scope", stationAdmin, PermStationRead, Global(), false},
		{"station admin cannot manage users", stationAdmin, PermUserManage, Global(), false},
		{"station admin cannot invite station admins", stationAdmin, PermStationAdminInvite, Global(), false},
		{"station admin can grant farmer access on own station", stationAdmin, PermFarmerGrant, Station("S1"), true},
		{"station admin cannot read audit", stationAdmin, PermAuditRead, Global(), false},

		{"farmer reads telemetry of own station", farmer, PermTelemetryRead, Station("S1"), true},
		{"farmer reads advisory", farmer, PermAdvisoryRead, Station("S1"), true},
		{"farmer denied on other station", farmer, PermTelemetryRead, Station("S2"), false},
		{"farmer cannot issue commands", farmer, PermCommandIssue, Station("S1"), false},
		{"farmer cannot write config", farmer, PermConfigWrite, Station("S1"), false},
		{"farmer cannot acknowledge alerts", farmer, PermAlertAck, Station("S1"), false},

		{"developer runs simulator", developer, PermSimulatorRun, Global(), true},
		{"developer reads simulated telemetry", developer, PermTelemetryReadSimulated, Global(), true},
		{"developer cannot read real telemetry", developer, PermTelemetryRead, Station("S1"), false},
		{"developer cannot issue commands", developer, PermCommandIssue, Station("S1"), false},
		{"developer cannot manage users", developer, PermUserManage, Global(), false},

		{"empty principal denied", Principal{}, PermStationRead, Station("S1"), false},
		{"unknown permission denied", admin, Permission("nope:nope"), Station("S1"), false},
		{"invalid resource scope denied", admin, PermStationRead, Scope{}, false},
		{"station resource without ID denied", admin, PermStationRead, Station(""), false},
	}
	for _, tt := range tests {
		if got := tt.p.Can(tt.perm, tt.scope); got != tt.want {
			t.Errorf("%s: Can() = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestInvalidAssignmentsGrantNothing(t *testing.T) {
	tests := []struct {
		name string
		a    Assignment
	}{
		{"zero value", Assignment{}},
		{"unknown role", Assignment{Role: Role("root"), Scope: Global()}},
		{"farmer with global scope", Assignment{Role: RoleFarmer, Scope: Global()}},
		{"station admin with global scope", Assignment{Role: RoleStationAdmin, Scope: Global()}},
		{"platform admin with station scope", Assignment{Role: RolePlatformAdmin, Scope: Station("S1")}},
		{"farmer with empty station ID", Assignment{Role: RoleFarmer, Scope: Station(" ")}},
		{"global scope carrying a station ID", Assignment{Role: RolePlatformAdmin, Scope: Scope{Kind: ScopeGlobal, StationID: "S1"}}},
		{"role without scope", Assignment{Role: RolePlatformAdmin}},
	}
	for _, tt := range tests {
		if err := tt.a.Validate(); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: Validate() = %v, want invalid", tt.name, err)
		}
		p := Principal{ID: "u1", Assignments: []Assignment{tt.a}}
		for _, perm := range AllPermissions() {
			if p.Can(perm, Global()) || p.Can(perm, Station("S1")) {
				t.Errorf("%s: invalid assignment granted %s", tt.name, perm)
			}
		}
	}
}

func TestPlatformAdminHoldsEveryPermission(t *testing.T) {
	admin := principal(RolePlatformAdmin, Global())
	for _, perm := range AllPermissions() {
		if !admin.Can(perm, Global()) {
			t.Errorf("platform admin should hold %s on global scope", perm)
		}
		if !globalOnly(perm) && !admin.Can(perm, Station("S1")) {
			t.Errorf("platform admin should hold %s on a station", perm)
		}
	}
}

func TestSafetyInvariants(t *testing.T) {
	never := []Permission{
		PermCommandIssue, PermConfigWrite, PermUserManage,
		PermStationAdminInvite, PermAuditRead, PermFirmwareManage,
	}
	for _, role := range []Role{RoleFarmer, RoleDeveloper} {
		for _, perm := range never {
			if _, ok := permissionsOf(role)[perm]; ok {
				t.Errorf("role %s must never hold %s", role, perm)
			}
		}
	}
	if _, ok := permissionsOf(RoleStationAdmin)[PermStationAdminInvite]; ok {
		t.Error("station admin must not be able to invite other station admins")
	}
}

func TestEveryRolePermissionIsDefined(t *testing.T) {
	known := newSet(allPermissions...)
	if len(known) != len(allPermissions) {
		t.Fatal("allPermissions contains duplicates")
	}
	for _, role := range []Role{RolePlatformAdmin, RoleStationAdmin, RoleFarmer, RoleDeveloper} {
		for perm := range permissionsOf(role) {
			if _, ok := known[perm]; !ok {
				t.Errorf("role %s holds undefined permission %s", role, perm)
			}
		}
	}
	if permissionsOf(Role("root")) != nil {
		t.Error("unknown role must have no permissions")
	}
}

func TestMultipleAssignments(t *testing.T) {
	p := Principal{ID: "u1", Assignments: []Assignment{
		{Role: RoleFarmer, Scope: Station("S1")},
		{Role: RoleStationAdmin, Scope: Station("S2")},
	}}
	if !p.Can(PermCommandIssue, Station("S2")) {
		t.Error("should issue commands on S2")
	}
	if p.Can(PermCommandIssue, Station("S1")) {
		t.Error("must not issue commands on S1 (farmer only)")
	}
	if !p.Can(PermTelemetryRead, Station("S1")) {
		t.Error("should read telemetry on S1")
	}
}

func TestRequire(t *testing.T) {
	farmer := principal(RoleFarmer, Station("S1"))

	if err := farmer.Require(PermTelemetryRead, Station("S1")); err != nil {
		t.Fatalf("Require() error = %v, want nil", err)
	}
	err := farmer.Require(PermCommandIssue, Station("S1"))
	if apperr.KindOf(err) != apperr.KindPermissionDenied {
		t.Fatalf("Require() kind = %v, want permission_denied", apperr.KindOf(err))
	}
	if got := apperr.MessageOf(err); got != "permission denied" {
		t.Fatalf("message leaks detail: %q", got)
	}
	err = Principal{}.Require(PermStationRead, Station("S1"))
	if apperr.KindOf(err) != apperr.KindUnauthenticated {
		t.Fatalf("Require() kind = %v, want unauthenticated", apperr.KindOf(err))
	}
}

func TestScopeKindString(t *testing.T) {
	if ScopeGlobal.String() != "global" || ScopeStation.String() != "station" || ScopeInvalid.String() != "invalid" {
		t.Fatal("unexpected ScopeKind names")
	}
}
