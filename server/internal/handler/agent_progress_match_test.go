package handler

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestMatchProgressWorkspace(t *testing.T) {
	adclaw := db.Workspace{ID: mustProgressUUID("11111111-1111-1111-1111-111111111111"), Name: "adclaw", Slug: "adclaw"}
	ads := db.Workspace{ID: mustProgressUUID("22222222-2222-2222-2222-222222222222"), Name: "ads", Slug: "ads"}
	other := db.Workspace{ID: mustProgressUUID("33333333-3333-3333-3333-333333333333"), Name: "AdClaw Lab", Slug: "adclaw-lab"}
	visible := []db.Workspace{adclaw, ads, other}

	got, status := matchProgressWorkspace(visible, "adclaw")
	if status != progressMatchOK || uuidToString(got.ID) != uuidToString(adclaw.ID) {
		t.Fatalf("exact slug: status=%v id=%s", status, uuidToString(got.ID))
	}

	got, status = matchProgressWorkspace(visible, "ADCLAW")
	if status != progressMatchOK || uuidToString(got.ID) != uuidToString(adclaw.ID) {
		t.Fatalf("case-insensitive name: status=%v", status)
	}

	_, status = matchProgressWorkspace(visible, "missing")
	if status != progressMatchNone {
		t.Fatalf("unknown workspace status=%v, want none", status)
	}

	_, status = matchProgressWorkspace(visible, "ad")
	if status != progressMatchAmbiguous {
		t.Fatalf("prefix ad status=%v, want ambiguous", status)
	}

	got, status = matchProgressWorkspace(visible, "11111111-1111-1111-1111-111111111111")
	if status != progressMatchOK || uuidToString(got.ID) != uuidToString(adclaw.ID) {
		t.Fatalf("id match: status=%v", status)
	}
}

func mustProgressUUID(s string) pgtype.UUID {
	id, err := parseUUIDLoose(s)
	if err != nil {
		panic(err)
	}
	return id
}
