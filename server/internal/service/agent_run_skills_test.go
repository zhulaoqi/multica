package service

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestMergeRunSkills_ProjectOverridesSameName(t *testing.T) {
	source := []db.Skill{
		{ID: testUUID(1), Name: "sql-gateway", Content: "org"},
		{ID: testUUID(2), Name: "org-only", Content: "keep"},
	}
	local := []db.Skill{
		{ID: testUUID(3), Name: "sql-gateway", Content: "project"},
		{ID: testUUID(4), Name: "project-only", Content: "local"},
	}

	got := mergeRunSkills(source, local)
	if len(got) != 3 {
		t.Fatalf("merged %d skills, want 3: %+v", len(got), namesOf(got))
	}
	byName := map[string]db.Skill{}
	for _, skill := range got {
		byName[skill.Name] = skill
	}
	if byName["sql-gateway"].Content != "project" {
		t.Fatalf("same-name skill kept %q, want project override", byName["sql-gateway"].Content)
	}
	if byName["org-only"].Content != "keep" {
		t.Fatalf("missing inherited org skill")
	}
	if byName["project-only"].Content != "local" {
		t.Fatalf("missing project skill")
	}
}

func TestMergeRunSkills_EmptyLocalKeepsSource(t *testing.T) {
	source := []db.Skill{{ID: testUUID(1), Name: "sql-gateway", Content: "org"}}
	got := mergeRunSkills(source, nil)
	if len(got) != 1 || got[0].Name != "sql-gateway" {
		t.Fatalf("got %+v, want the source skill", namesOf(got))
	}
}

func namesOf(skills []db.Skill) []string {
	names := make([]string, len(skills))
	for i, skill := range skills {
		names[i] = skill.Name
	}
	return names
}

func TestMergeRunSkills_StableNameOrder(t *testing.T) {
	got := mergeRunSkills(
		[]db.Skill{{ID: pgtype.UUID{Valid: true}, Name: "zeta"}},
		[]db.Skill{{ID: pgtype.UUID{Valid: true}, Name: "alpha"}},
	)
	if len(got) != 2 || got[0].Name != "alpha" || got[1].Name != "zeta" {
		t.Fatalf("order = %v, want alpha then zeta", namesOf(got))
	}
}
