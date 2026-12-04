package httpapi_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// rest issues an admin JSON request and registers the body for closing.
func (h *harness) rest(method, path string, body any, c *http.Cookie) *http.Response {
	h.t.Helper()
	resp := do(h.t, adminReq(h.t, method, h.TS.URL+path, body, c))
	h.t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func decodeJSON(t *testing.T, resp *http.Response, v any) {
	t.Helper()
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatalf("decode: %v", err)
	}
}

func expectStatus(t *testing.T, resp *http.Response, status int, code string) {
	t.Helper()
	if resp.StatusCode != status {
		t.Fatalf("status %d, want %d", resp.StatusCode, status)
	}
	if code != "" {
		if got := errCode(t, resp); got != code {
			t.Fatalf("error code %q, want %q", got, code)
		}
	}
}

// requireAudit asserts an audit_log row exists for action+resource, made by
// the given actor.
func (h *harness) requireAudit(action, resourceID, actorUUID string) {
	h.t.Helper()
	entries, err := h.Audit.ListAuditEntries(context.Background(), 100)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, e := range entries {
		if e.Action == action && e.ResourceID == resourceID {
			if e.ActorUUID != actorUUID || e.ActorType != store.ActorTypeAdmin {
				h.t.Errorf("%s audit actor = %q/%q, want admin %q", action, e.ActorUUID, e.ActorType, actorUUID)
			}
			return
		}
	}
	h.t.Errorf("no %s audit entry for %s", action, resourceID)
}

func (h *harness) adminUUID() string {
	h.t.Helper()
	u, err := h.AdminUsers.GetAdminUserByUsername(context.Background(), "admin")
	if err != nil {
		h.t.Fatal(err)
	}
	return u.UUID
}

// A card enrolled over REST starts in created and waits for a door; the
// first door grant moves it to pending_permission_assignment.
func TestAdminREST_CredentialEnrollAndFirstDoor(t *testing.T) {
	h := newHarness(t, harnessOptions{})

	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/credentials", "not-an-object", h.Admin), http.StatusBadRequest, "bad_json")
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/credentials", map[string]any{"expires_at": "2030-01-01T00:00:00Z"}, h.Admin), http.StatusBadRequest, "invalid_card_uid")
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/credentials", map[string]any{"card_uid": "04:A3:2B:1C", "expires_at": "tomorrow"}, h.Admin), http.StatusBadRequest, "invalid_expires_at")

	resp := h.rest(http.MethodPost, "/admin/v1/credentials", map[string]any{"card_uid": "04:A3:2B:1C", "inactivity_limit_days": 30, "expires_at": "2030-01-01T00:00:00Z"}, h.Admin)
	expectStatus(t, resp, http.StatusCreated, "")
	var created struct {
		Credential types.CredentialInfo `json:"credential"`
	}
	decodeJSON(t, resp, &created)
	m := created.Credential
	if m.State != "created" || m.StateChangedAt == "" || m.CreatedByUUID != h.adminUUID() {
		t.Fatalf("created credential = %+v", m)
	}
	h.requireAudit("credential.create", m.CredentialID, h.adminUUID())

	var waiting types.ListPendingAuthorizationsResponse
	decodeJSON(t, h.rest(http.MethodGet, "/admin/v1/credentials/pending", nil, h.Admin), &waiting)
	if len(waiting.Credentials) != 1 || waiting.Credentials[0].CredentialID != m.CredentialID {
		t.Fatalf("credentials waiting for a door = %+v", waiting.Credentials)
	}

	h.seedDoor("front")
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/doors/front/grants", map[string]any{"credential_id": m.CredentialID}, h.Admin), http.StatusCreated, "")
	var got struct {
		Credential types.CredentialInfo `json:"credential"`
	}
	decodeJSON(t, h.rest(http.MethodGet, "/admin/v1/credentials/"+m.CredentialID, nil, h.Admin), &got)
	if got.Credential.State != "pending_permission_assignment" || got.Credential.ExpiresAt != "2030-01-01T00:00:00Z" || got.Credential.ActivatedAt != "" {
		t.Fatalf("credential after its first door = %+v", got.Credential)
	}
	h.requireAudit("credential.state", m.CredentialID, h.adminUUID())
	expectStatus(t, h.rest(http.MethodGet, "/admin/v1/credentials/no-such", nil, h.Admin), http.StatusNotFound, "not_found")
}

// Archive is the only hold on a credential: there is no disable route.
func TestAdminREST_CredentialArchive(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	m := h.seedActiveCredential("dddddddd-0000-4000-8000-0000000000c1")

	if resp := h.rest(http.MethodPost, "/admin/v1/credentials/"+m+"/disable", nil, h.Admin); resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("disable route still served: %d", resp.StatusCode)
	}

	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/credentials/"+m+"/archive", nil, h.Admin), http.StatusOK, "")
	rec, _ := h.Credentials.GetCredential(context.Background(), m)
	if rec.State != store.CredentialStateArchived || rec.ArchivedByUUID != h.adminUUID() {
		t.Fatalf("archive = state %q by %q", rec.State, rec.ArchivedByUUID)
	}
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/credentials/"+m+"/archive", nil, h.Admin), http.StatusConflict, "already_archived")
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/credentials/no-such/archive", nil, h.Admin), http.StatusNotFound, "not_found")
}

// The credential listing exposes the opaque ID, never the card's hash or
// any part of it: only the server ever handles the hash.
func TestAdminREST_CredentialListNeverExposesTheHash(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	m := h.seedActiveCredential("dddddddd-0000-4000-8000-0000000000c2")
	h.enroll(m, "04:A3:2B:1C")
	raw, _ := service.ParseCardUID("04:A3:2B:1C")
	hashHex := hex.EncodeToString(service.HashCardUID(raw, testCredentialHashSecret))

	resp := h.rest(http.MethodGet, "/admin/v1/credentials", nil, h.Admin)
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"credential_id":"`+m+`"`) {
		t.Fatalf("listing lacks the credential ID: %s", body)
	}
	if strings.Contains(string(body), "credential_hash") || strings.Contains(string(body), hashHex[:8]) {
		t.Fatalf("listing exposes the hash: %s", body)
	}
}

func TestAdminREST_EnrollConflicts(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	ctx := context.Background()

	active := h.seedActiveCredential("dddddddd-0000-4000-8000-0000000000d1")
	h.enroll(active, "04:00:00:01")
	// Make it active: a door, then a successful scan.
	h.seedDoor("front")
	h.grant(active, "front")
	if _, err := h.Credentials.RecordGrantedAccess(ctx, active, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := h.Credentials.CreateCredential(ctx, "dddddddd-0000-4000-8000-0000000000d2", "", testHash("dddddddd-0000-4000-8000-0000000000d2"), nil, nil); err != nil {
		t.Fatal(err)
	}
	h.enroll("dddddddd-0000-4000-8000-0000000000d2", "04:00:00:02")
	archived := h.seedActiveCredential("dddddddd-0000-4000-8000-0000000000d3")
	h.enroll(archived, "04:00:00:03")
	if _, err := h.Credentials.ArchiveCredential(ctx, archived, ""); err != nil {
		t.Fatal(err)
	}

	cases := []struct{ uid, code string }{
		{"04:00:00:01", "duplicate_credential_active"},
		{"04:00:00:02", "duplicate_credential_pending"},
		{"04:00:00:03", "duplicate_credential_inactive"},
	}
	for _, tc := range cases {
		resp := h.rest(http.MethodPost, "/admin/v1/credentials", map[string]string{"card_uid": tc.uid}, h.Admin)
		expectStatus(t, resp, http.StatusConflict, tc.code)
	}
}

func TestAdminREST_DoorGrants(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.seedDoor("door-a")
	m := h.seedActiveCredential("dddddddd-0000-4000-8000-0000000000e1")
	grant := "/admin/v1/doors/door-a/grants"

	expectStatus(t, h.rest(http.MethodPost, grant, map[string]string{}, h.Admin), http.StatusBadRequest, "missing_credential_id")
	expectStatus(t, h.rest(http.MethodPost, grant, map[string]string{"credential_id": m, "expires_at": "later"}, h.Admin), http.StatusBadRequest, "invalid_expires_at")
	// time_restriction is not enforced, so it is refused rather than ignored.
	expectStatus(t, h.rest(http.MethodPost, grant, map[string]string{"credential_id": m, "time_restriction": `{"days":"mon-fri"}`}, h.Admin), http.StatusBadRequest, "bad_json")
	expectStatus(t, h.rest(http.MethodPost, grant, map[string]string{"credential_id": "no-such"}, h.Admin), http.StatusNotFound, "not_found")
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/doors/no-door/grants", map[string]string{"credential_id": m}, h.Admin), http.StatusNotFound, "door_not_found")
	expectStatus(t, h.rest(http.MethodPost, grant, map[string]string{"credential_id": m, "expires_at": "2030-06-01T00:00:00Z"}, h.Admin), http.StatusCreated, "")
	expectStatus(t, h.rest(http.MethodPost, grant, map[string]string{"credential_id": m}, h.Admin), http.StatusConflict, "authorization_exists")

	// Listing grants is not permission to revoke one.
	lister := h.sessionWith([]string{permissions.DoorGrantList}, false)
	expectStatus(t, h.rest(http.MethodDelete, grant+"/"+m, nil, lister), http.StatusForbidden, "forbidden")

	var byDoor, byCredential types.ListDoorGrantsResponse
	decodeJSON(t, h.rest(http.MethodGet, grant, nil, h.Admin), &byDoor)
	decodeJSON(t, h.rest(http.MethodGet, "/admin/v1/credentials/"+m+"/grants", nil, h.Admin), &byCredential)
	for name, l := range map[string]types.ListDoorGrantsResponse{"by door": byDoor, "by credential": byCredential} {
		if len(l.Authorizations) != 1 {
			t.Fatalf("%s: %d authorizations", name, len(l.Authorizations))
		}
		a := l.Authorizations[0]
		if a.CredentialID != m || a.DoorID != "door-a" || a.ExpiresAt != "2030-06-01T00:00:00Z" || a.GrantedByUUID != h.adminUUID() || a.RevokedAt != "" {
			t.Fatalf("%s: %+v", name, a)
		}
	}

	expectStatus(t, h.rest(http.MethodDelete, grant+"/"+m, nil, h.Admin), http.StatusOK, "")
	expectStatus(t, h.rest(http.MethodDelete, grant+"/"+m, nil, h.Admin), http.StatusNotFound, "not_found")
	decodeJSON(t, h.rest(http.MethodGet, grant, nil, h.Admin), &byDoor)
	if len(byDoor.Authorizations) != 1 || byDoor.Authorizations[0].RevokedAt == "" || byDoor.Authorizations[0].RevokedByUUID != h.adminUUID() {
		t.Fatalf("after revoke: %+v", byDoor.Authorizations)
	}

	// A retired door takes no new grants and no new modules.
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/doors/door-a/retire", nil, h.Admin), http.StatusOK, "")
	expectStatus(t, h.rest(http.MethodPost, grant, map[string]string{"credential_id": m}, h.Admin), http.StatusConflict, "door_retired")
	h.discover("ac-0000000000aa")
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/modules/ac-0000000000aa/commission", map[string]string{"door_id": "door-a"}, h.Admin), http.StatusConflict, "door_retired")
}

func TestAdminREST_ModulesAndDoors(t *testing.T) {
	h := newHarness(t, harnessOptions{})

	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/doors", "x", h.Admin), http.StatusBadRequest, "bad_json")
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/doors", map[string]string{"door_id": "front"}, h.Admin), http.StatusBadRequest, "validation_error")
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/doors", map[string]string{"door_id": "front", "name": "Front Door"}, h.Admin), http.StatusCreated, "")
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/doors", map[string]string{"door_id": "front", "name": "Again"}, h.Admin), http.StatusConflict, "door_id_taken")
	var doors types.ListDoorsResponse
	decodeJSON(t, h.rest(http.MethodGet, "/admin/v1/doors", nil, h.Admin), &doors)
	if len(doors.Doors) != 1 || doors.Doors[0].Name != "Front Door" {
		t.Fatalf("doors = %+v", doors.Doors)
	}

	// Modules are commissioned from discovery; no route creates one by ID.
	h.discover("ac-0000000000a1")
	h.discover("pm-0000000000c1")
	reg := "/admin/v1/modules"
	commission := reg + "/ac-0000000000a1/commission"
	expectStatus(t, h.rest(http.MethodPost, commission, "x", h.Admin), http.StatusBadRequest, "bad_json")
	expectStatus(t, h.rest(http.MethodPost, reg+"/ac-00000000dead/commission", map[string]string{"door_id": "front"}, h.Admin), http.StatusNotFound, "not_found")
	expectStatus(t, h.rest(http.MethodPost, commission, map[string]string{}, h.Admin), http.StatusBadRequest, "module_door_required")
	expectStatus(t, h.rest(http.MethodPost, commission, map[string]string{"door_id": "nowhere"}, h.Admin), http.StatusBadRequest, "door_not_found")
	expectStatus(t, h.rest(http.MethodPost, commission, map[string]string{"module_type": "toaster"}, h.Admin), http.StatusBadRequest, "invalid_module_type")
	// The ID's prefix is the type: a request naming the other type is refused.
	expectStatus(t, h.rest(http.MethodPost, commission, map[string]string{"module_type": "provisioning_enrollment_unit", "location": "Front desk"}, h.Admin), http.StatusBadRequest, "module_type_mismatch")
	expectStatus(t, h.rest(http.MethodPost, reg+"/pm-0000000000c1/commission", map[string]string{"module_type": "access_control_unit", "door_id": "front"}, h.Admin), http.StatusBadRequest, "module_type_mismatch")
	expectStatus(t, h.rest(http.MethodPost, commission, map[string]string{"door_id": "front", "display_name": "Front reader"}, h.Admin), http.StatusOK, "")
	expectStatus(t, h.rest(http.MethodPost, commission, map[string]string{"door_id": "front"}, h.Admin), http.StatusConflict, "module_already_commissioned")

	h.discover("door-legacy")
	expectStatus(t, h.rest(http.MethodPost, reg+"/door-legacy/commission", map[string]string{"door_id": "front"}, h.Admin), http.StatusBadRequest, "invalid_module_id")

	peu := reg + "/pm-0000000000c1/commission"
	expectStatus(t, h.rest(http.MethodPost, peu, map[string]string{"module_type": "provisioning_enrollment_unit", "door_id": "front"}, h.Admin), http.StatusBadRequest, "module_door_not_allowed")
	expectStatus(t, h.rest(http.MethodPost, peu, map[string]string{}, h.Admin), http.StatusBadRequest, "module_location_required")
	expectStatus(t, h.rest(http.MethodPost, peu, map[string]string{"module_type": "provisioning_enrollment_unit", "location": "Front desk"}, h.Admin), http.StatusOK, "")

	expectStatus(t, h.rest(http.MethodPost, reg+"/ac-0000000000a1/details", map[string]string{"display_name": "Front entrance", "location": ""}, h.Admin), http.StatusOK, "")
	expectStatus(t, h.rest(http.MethodPost, reg+"/ac-0000000000a1/details", map[string]string{"door_id": "other"}, h.Admin), http.StatusBadRequest, "bad_json")

	var got struct {
		Module types.ModuleInfo `json:"module"`
	}
	decodeJSON(t, h.rest(http.MethodGet, reg+"/ac-0000000000a1", nil, h.Admin), &got)
	if got.Module.ModuleID != "ac-0000000000a1" || got.Module.DoorID != "front" || got.Module.DisplayName != "Front entrance" {
		t.Fatalf("module = %+v", got.Module)
	}
	expectStatus(t, h.rest(http.MethodGet, reg+"/ghost", nil, h.Admin), http.StatusNotFound, "not_found")
	var list types.ListModulesResponse
	decodeJSON(t, h.rest(http.MethodGet, reg, nil, h.Admin), &list)
	if len(list.Modules) != 3 { // two commissioned + the legacy discovered module
		t.Fatalf("modules = %+v", list.Modules)
	}

	// Retire needs the door's modules revoked first; both are permanent.
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/doors/front/retire", nil, h.Admin), http.StatusConflict, "door_has_active_modules")
	expectStatus(t, h.rest(http.MethodPost, reg+"/ac-0000000000a1/revoke", nil, h.Admin), http.StatusOK, "")
	expectStatus(t, h.rest(http.MethodPost, reg+"/ac-0000000000a1/revoke", nil, h.Admin), http.StatusConflict, "module_revoked")
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/doors/front/retire", nil, h.Admin), http.StatusOK, "")
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/doors/front/retire", nil, h.Admin), http.StatusConflict, "door_retired")
	var door struct {
		Door types.DoorInfo `json:"door"`
	}
	decodeJSON(t, h.rest(http.MethodGet, "/admin/v1/doors/front", nil, h.Admin), &door)
	if !door.Door.Retired {
		t.Fatalf("door after retire = %+v", door.Door)
	}
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/doors", map[string]string{"door_id": "front", "name": "New Front"}, h.Admin), http.StatusConflict, "door_id_taken")
}

func TestAdminREST_HealthReportsAuditState(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	var body map[string]any
	resp := h.rest(http.MethodGet, "/admin/v1/health", nil, h.Admin)
	expectStatus(t, resp, http.StatusOK, "")
	decodeJSON(t, resp, &body)
	audit, ok := body["audit"].(map[string]any)
	if !ok {
		t.Fatalf("health body = %v, want an audit section", body)
	}
	if audit["consecutive_failures"] != float64(0) {
		t.Fatalf("audit health = %v", audit)
	}
	if integrity, ok := body["integrity"].(map[string]any); !ok || integrity["errors"] != float64(0) || body["ok"] != true {
		t.Fatalf("health body = %v, want integrity with no errors and ok", body)
	}

	// A contradictory record found anywhere holds ok false (audit Q6).
	h.Integrity.Record(nil, "test contradiction")
	resp = h.rest(http.MethodGet, "/admin/v1/health", nil, h.Admin)
	body = nil
	decodeJSON(t, resp, &body)
	if integrity := body["integrity"].(map[string]any); integrity["errors"] != float64(1) || body["ok"] != false {
		t.Fatalf("health after an integrity error = %v", body)
	}
}
