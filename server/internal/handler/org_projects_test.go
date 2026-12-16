package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestListOrgUnits_ShowsDepartmentProjectsToLeads covers the department project
// list on the org page: a project appears under its owning department for the
// members who can access it, and a lead above that department sees projects
// their reports created.
func TestListOrgUnits_ShowsDepartmentProjectsToLeads(t *testing.T) {
	requireDB(t)
	cleanupOrgUnits(t)
	markOrganizationWorkspace(t)
	admin := createOrgTestAdmin(t, "org-projects-admin@example.com")
	lead := createPermissionTestMember(t, "org-projects-lead@example.com")
	report := createPermissionTestMember(t, "org-projects-report@example.com")
	outsider := createPermissionTestMember(t, "org-projects-outside@example.com")

	rootID := createOrgUnitAs(t, admin, "研发中心", "")
	childID := createOrgUnitAs(t, admin, "研发三组", rootID)
	otherID := createOrgUnitAs(t, admin, "市场部", "")
	setOrgUnitLead(t, rootID, lead)
	setOrgUnitLead(t, childID, report)
	placeOrgMember(t, lead, rootID)
	placeOrgMember(t, report, childID)
	placeOrgMember(t, outsider, otherID)

	projectID := createOrganizationProject(t, "org-projects-idp", childID)

	list := func(req *http.Request) orgTreeResponse {
		t.Helper()
		rec := httptest.NewRecorder()
		testHandler.ListOrgUnits(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("list org units status = %d: %s", rec.Code, rec.Body.String())
		}
		var out orgTreeResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode org tree: %v %s", err, rec.Body.String())
		}
		return out
	}

	leadTree := list(newRequestAs(lead, "GET", "/api/org/units", nil))
	if len(leadTree.Projects) != 1 {
		t.Fatalf("ancestor lead projects = %+v, want the child department project", leadTree.Projects)
	}
	got := leadTree.Projects[0]
	if got.ID != projectID || got.Slug != "org-projects-idp" || got.OrgUnitID != childID || got.Name == "" {
		t.Fatalf("ancestor lead project = %+v, want id %s under %s", got, projectID, childID)
	}

	reportTree := list(newRequestAs(report, "GET", "/api/org/units", nil))
	if len(reportTree.Projects) != 1 || reportTree.Projects[0].ID != projectID {
		t.Fatalf("owning department lead projects = %+v, want the project", reportTree.Projects)
	}

	outsiderTree := list(newRequestAs(outsider, "GET", "/api/org/units", nil))
	if len(outsiderTree.Projects) != 0 {
		t.Fatalf("outside department projects = %+v, want none", outsiderTree.Projects)
	}

	adminTree := list(operatorRequest(admin, "GET", "/api/org/units", nil))
	if len(adminTree.Projects) != 1 || adminTree.Projects[0].ID != projectID {
		t.Fatalf("operator projects = %+v, want the project", adminTree.Projects)
	}
}

// TestListOrgUnits_AncestorLeadReadsOwnDepartmentInProject covers a lead
// above a project's owning department opening that project: their org view is
// their own department's subtree, not only the owning department's, so their
// team roster and sibling teams come along.
func TestListOrgUnits_AncestorLeadReadsOwnDepartmentInProject(t *testing.T) {
	requireDB(t)
	cleanupOrgUnits(t)
	markOrganizationWorkspace(t)
	admin := createOrgTestAdmin(t, "org-project-lead-admin@example.com")
	lead := createPermissionTestMember(t, "org-project-lead-root@example.com")
	sibling := createPermissionTestMember(t, "org-project-lead-sibling@example.com")
	report := createPermissionTestMember(t, "org-project-lead-report@example.com")
	outsider := createPermissionTestMember(t, "org-project-lead-outside@example.com")

	rootID := createOrgUnitAs(t, admin, "研发部", "")
	siblingID := createOrgUnitAs(t, admin, "开发一组", rootID)
	ownedID := createOrgUnitAs(t, admin, "开发三组", rootID)
	otherID := createOrgUnitAs(t, admin, "市场部", "")
	setOrgUnitLead(t, rootID, lead)
	placeOrgMember(t, lead, rootID)
	placeOrgMember(t, sibling, siblingID)
	placeOrgMember(t, report, ownedID)
	placeOrgMember(t, outsider, otherID)

	projectID := createOrganizationProject(t, "org-project-lead-idp", ownedID)
	req := newRequestAs(lead, "GET", "/api/org/units", nil)
	req.Header.Set("X-Workspace-ID", projectID)
	rec := httptest.NewRecorder()
	testHandler.ListOrgUnits(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("project org units status = %d: %s", rec.Code, rec.Body.String())
	}
	var out orgTreeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode project org tree: %v %s", err, rec.Body.String())
	}
	units := map[string]bool{}
	for _, unit := range out.Units {
		units[unit.ID] = true
	}
	for _, id := range []string{rootID, siblingID, ownedID} {
		if !units[id] {
			t.Fatalf("unit %s missing from ancestor lead's project org view: %+v", id, out.Units)
		}
	}
	if units[otherID] {
		t.Fatalf("outside department leaked into ancestor lead's project org view: %+v", out.Units)
	}
	members := map[string]bool{}
	for _, member := range out.Members {
		members[member.UserID] = true
	}
	if !members[sibling] || !members[report] {
		t.Fatalf("ancestor lead's project roster = %+v, want sibling %s and report %s", out.Members, sibling, report)
	}
}
