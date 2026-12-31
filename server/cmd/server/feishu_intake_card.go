package main

import (
	"context"
	"log/slog"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/handler"
	"github.com/multica-ai/multica/server/internal/integrations/lark"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// registerIntakeCardDelivery sends intake decision and progress cards.
// A person who bound the Feishu bot on their primary agent receives the card
// from that bot. Everyone else with a 易研 login identity receives it from
// the 易研 app. The in-app inbox stays the record of the same notice.
func registerIntakeCardDelivery(queries *db.Queries, h *handler.Handler) {
	client := h.LarkAPIClient
	appID := strings.TrimSpace(os.Getenv("MULTICA_FEISHU_APP_ID"))
	appSecret := strings.TrimSpace(os.Getenv("MULTICA_FEISHU_APP_SECRET"))
	if client == nil && appID != "" && appSecret != "" {
		client = lark.NewHTTPAPIClient(lark.HTTPClientConfig{Logger: slog.Default()})
	}
	if client == nil {
		return
	}
	service.DeliverIntakeCard = func(ctx context.Context, workspaceID, userID, issueID pgtype.UUID, title, text string) error {
		target, ok := resolveIntakeCardTarget(ctx, queries, h.LarkInstallations, appID, appSecret, workspaceID, userID)
		if !ok {
			return nil
		}
		button := "打开对话"
		if title == "Agent 不在线" || title == "需要维护" || (title == "已恢复" && strings.Contains(text, "机器")) {
			button = "去维护"
		}
		link := appURLFromEnv()
		slug := ""
		if ws, err := queries.GetWorkspace(ctx, workspaceID); err == nil {
			slug = ws.Slug
		}
		if slug != "" {
			link = strings.TrimRight(link, "/") + "/" + slug + "/intake"
		}
		if issueID.Valid {
			link += "/" + util.UUIDToString(issueID)
		}
		if button == "去维护" && slug != "" {
			link = strings.TrimRight(appURLFromEnv(), "/") + "/" + slug + "/intake?mode=manage"
		}
		card, err := lark.IntakeCard(title, text, button, link)
		if err != nil {
			return err
		}
		return lark.SendPersonalCard(client, ctx, target.creds, target.openID, card)
	}
}

// resolveIntakeCardTarget picks the bot that should deliver one intake card.
// The primary-agent bot wins when that person has bound it. A miss falls
// back to the 易研 login app, whose open_id is the login identity.
func resolveIntakeCardTarget(
	ctx context.Context,
	queries *db.Queries,
	installations *lark.InstallationService,
	appID, appSecret string,
	workspaceID, userID pgtype.UUID,
) (feishuInboxTarget, bool) {
	if queries == nil || !userID.Valid {
		return feishuInboxTarget{}, false
	}
	if installations != nil && workspaceID.Valid {
		if target, ok := resolvePrimaryAgentBot(ctx, queries, installations, userID, workspaceID); ok {
			return target, true
		}
	}
	if appID == "" || appSecret == "" {
		return feishuInboxTarget{}, false
	}
	ident, err := queries.GetFeishuIdentityByUserID(ctx, userID)
	if err != nil {
		if !isNoRows(err) {
			slog.Warn("intake card: feishu identity lookup failed", "error", err)
		}
		return feishuInboxTarget{}, false
	}
	if ident.OpenID == "" {
		return feishuInboxTarget{}, false
	}
	return feishuInboxTarget{
		openID: ident.OpenID,
		creds:  lark.InstallationCredentials{AppID: appID, AppSecret: appSecret, Region: lark.RegionFeishu},
	}, true
}

// resolvePrimaryAgentBot uses the Feishu bot mounted on the recipient's
// primary agent, and the open_id stored when that person bound the bot.
// A project primary is often a projection, so the bot lives on the source
// agent and may sit in another workspace than the intake issue.
func resolvePrimaryAgentBot(
	ctx context.Context,
	queries *db.Queries,
	installations *lark.InstallationService,
	userID, workspaceID pgtype.UUID,
) (feishuInboxTarget, bool) {
	if queries == nil || installations == nil || !userID.Valid || !workspaceID.Valid {
		return feishuInboxTarget{}, false
	}
	row, err := queries.FindMentionBotBinding(ctx, db.FindMentionBotBindingParams{
		OwnerID:     userID,
		WorkspaceID: workspaceID,
	})
	if err != nil || row.ChannelUserID == "" {
		if err != nil && !isNoRows(err) {
			slog.Warn("intake card: primary bot lookup failed", "error", err)
		}
		return feishuInboxTarget{}, false
	}
	decoded, err := lark.DecodeInstallation(row.ChannelInstallation)
	if err != nil {
		slog.Warn("intake card: primary bot installation decode failed", "error", err)
		return feishuInboxTarget{}, false
	}
	creds, err := installations.Credentials(decoded)
	if err != nil {
		slog.Warn("intake card: primary bot credentials failed", "error", err)
		return feishuInboxTarget{}, false
	}
	return feishuInboxTarget{creds: creds, openID: row.ChannelUserID}, true
}
