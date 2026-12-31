package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/multica-ai/multica/server/internal/integrations/lark"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/internal/util/secretbox"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestResolveIntakeCardTargetWithoutDatabase(t *testing.T) {
	wsID, err := util.ParseUUID("00000000-0000-0000-0000-000000000001")
	if err != nil {
		t.Fatal(err)
	}
	userID, err := util.ParseUUID("00000000-0000-0000-0000-000000000002")
	if err != nil {
		t.Fatal(err)
	}
	_, ok := resolveIntakeCardTarget(context.Background(), nil, nil, "cli_yiyan", "secret", wsID, userID)
	if ok {
		t.Fatal("a card with no database should not pick a bot")
	}
}

func TestResolveIntakeCardTargetPrefersBoundPrimaryBot(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	ctx := context.Background()
	fx := workspaceFixture(t)
	userID := fx.User(t, "Intake card recipient", "intake-card-bound@multica.ai")
	fx.Member(t, testWorkspaceID, userID, "member")
	agentID := fx.Agent(t, "intake-card-primary", "", testutil.Cols{
		"owner_id":   userID,
		"is_primary": true,
	})

	box, err := secretbox.New(make([]byte, secretbox.KeySize))
	if err != nil {
		t.Fatalf("secretbox.New: %v", err)
	}
	sealed, err := box.Seal([]byte("primary-bot-secret"))
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	config, err := json.Marshal(map[string]string{
		"app_id":               "cli_primary_bot",
		"app_secret_encrypted": base64.StdEncoding.EncodeToString(sealed),
		"region":               "feishu",
	})
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	instID := fx.Insert(t, "channel_installation", testutil.Cols{
		"workspace_id":      testWorkspaceID,
		"agent_id":          agentID,
		"channel_type":      "feishu",
		"config":            config,
		"installer_user_id": userID,
		"status":            "active",
	})
	fx.Insert(t, "channel_user_binding", testutil.Cols{
		"workspace_id":    testWorkspaceID,
		"multica_user_id": userID,
		"installation_id": instID,
		"channel_type":    "feishu",
		"channel_user_id": "ou_primary_bot",
	})

	queries := db.New(testPool)
	installSvc, err := lark.NewInstallationService(queries, box)
	if err != nil {
		t.Fatalf("NewInstallationService: %v", err)
	}
	wsID, err := util.ParseUUID(testWorkspaceID)
	if err != nil {
		t.Fatalf("workspace id: %v", err)
	}
	recipient, err := util.ParseUUID(userID)
	if err != nil {
		t.Fatalf("user id: %v", err)
	}

	target, ok := resolveIntakeCardTarget(ctx, queries, installSvc, "cli_yiyan", "yiyan-secret", wsID, recipient)
	if !ok {
		t.Fatal("bound primary bot should deliver the card")
	}
	if target.creds.AppID != "cli_primary_bot" || target.openID != "ou_primary_bot" {
		t.Fatalf("got app=%q open_id=%q, want the bound primary bot", target.creds.AppID, target.openID)
	}
	if target.creds.AppSecret != "primary-bot-secret" {
		t.Fatalf("primary bot secret was not decrypted")
	}
}

func TestResolveIntakeCardTargetFallsBackToYiyan(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	ctx := context.Background()
	fx := workspaceFixture(t)
	userID := fx.User(t, "Intake card unbound", "intake-card-unbound@multica.ai")
	fx.Member(t, testWorkspaceID, userID, "member")
	queries := db.New(testPool)
	recipient, err := util.ParseUUID(userID)
	if err != nil {
		t.Fatalf("user id: %v", err)
	}
	if err := queries.SaveFeishuIdentity(ctx, db.SaveFeishuIdentityParams{
		UserID: recipient, OpenID: "ou_yiyan_login", UnionID: "on_yiyan_login",
		Email: "intake-card-unbound@multica.ai", Name: "Intake card unbound",
	}); err != nil {
		t.Fatalf("save identity: %v", err)
	}
	fx.Cleanup(t, `DELETE FROM feishu_identity WHERE user_id = $1`, userID)

	wsID, err := util.ParseUUID(testWorkspaceID)
	if err != nil {
		t.Fatalf("workspace id: %v", err)
	}
	target, ok := resolveIntakeCardTarget(ctx, queries, nil, "cli_yiyan", "yiyan-secret", wsID, recipient)
	if !ok {
		t.Fatal("an unbound user with a 易研 login should still receive the card")
	}
	if target.creds.AppID != "cli_yiyan" || target.openID != "ou_yiyan_login" {
		t.Fatalf("got app=%q open_id=%q, want the 易研 app", target.creds.AppID, target.openID)
	}
}

func TestResolveIntakeCardTargetSkipsWithoutBotOrIdentity(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	fx := workspaceFixture(t)
	userID := fx.User(t, "Intake card silent", "intake-card-silent@multica.ai")
	fx.Member(t, testWorkspaceID, userID, "member")
	wsID, err := util.ParseUUID(testWorkspaceID)
	if err != nil {
		t.Fatalf("workspace id: %v", err)
	}
	recipient, err := util.ParseUUID(userID)
	if err != nil {
		t.Fatalf("user id: %v", err)
	}
	_, ok := resolveIntakeCardTarget(context.Background(), db.New(testPool), nil, "cli_yiyan", "yiyan-secret", wsID, recipient)
	if ok {
		t.Fatal("a user with neither a bound bot nor a 易研 login should not receive a card")
	}
}
