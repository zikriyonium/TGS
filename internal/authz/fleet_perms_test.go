package authz

import "testing"

func TestFleetPermissionsBelongToThePlatformAdminOnly(t *testing.T) {
	for _, perm := range []Permission{PermStationManage, PermDeviceManage} {
		if !globalOnly(perm) {
			t.Errorf("%s must be global-only", perm)
		}

		admin := principal(RolePlatformAdmin, Global())
		if !admin.Can(perm, Global()) {
			t.Errorf("platform admin must hold %s globally", perm)
		}
		if admin.Can(perm, Station("S1")) {
			t.Errorf("%s must not be usable on a single station", perm)
		}

		for _, role := range []Role{RoleStationAdmin, RoleFarmer, RoleDeveloper} {
			if _, ok := permissionsOf(role)[perm]; ok {
				t.Errorf("role %s must not hold %s", role, perm)
			}
		}
	}
}
