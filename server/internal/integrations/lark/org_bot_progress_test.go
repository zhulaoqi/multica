package lark

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

type orgBotProgressFake struct {
	reply string
	calls []string
}

func (f *orgBotProgressFake) AnswerProgress(_ context.Context, _ pgtype.UUID, text string) (string, error) {
	f.calls = append(f.calls, text)
	return f.reply, nil
}

func TestOrgBot_ProgressQuestionDoesNotDispatch(t *testing.T) {
	dispatcher := &orgBotDispatcherFake{dispatch: createdPayDispatch("看下adclaw下面的工作情况")}
	h := newOrgBotHarness(t, boundIdentity(), testOrganization(), dispatcher)
	progress := &orgBotProgressFake{reply: "adclaw 进行中的事项：\n1. ADC-3 — 发布检查（进行中）"}
	h.bot.cfg.Progress = progress
	h.bot.cfg.Router = payRoute()

	res, err := h.bot.Handle(context.Background(), p2pText("m-progress", "看下adclaw下面的工作情况"))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(dispatcher.calls) != 0 {
		t.Fatalf("progress question dispatched: %+v", dispatcher.calls)
	}
	if len(progress.calls) != 1 || progress.calls[0] != "看下adclaw下面的工作情况" {
		t.Fatalf("progress calls = %v", progress.calls)
	}
	if len(h.client.textSent) == 0 || !strings.Contains(h.client.textSent[0].Text, "ADC-3") {
		t.Fatalf("reply = %+v", h.client.textSent)
	}
	if res.Outcome != OutcomeIngested {
		t.Fatalf("outcome = %s, want ingested", res.Outcome)
	}
}

func TestOrgBot_UnclearQuestionAsksBeforeDispatch(t *testing.T) {
	dispatcher := &orgBotDispatcherFake{dispatch: createdPayDispatch("看下")}
	h := newOrgBotHarness(t, boundIdentity(), testOrganization(), dispatcher)
	progress := &orgBotProgressFake{reply: "这是要查进度，还是要派一件新活？"}
	h.bot.cfg.Progress = progress
	h.bot.cfg.Router = payRoute()

	if _, err := h.bot.Handle(context.Background(), p2pText("m-clarify", "看下")); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(dispatcher.calls) != 0 {
		t.Fatalf("unclear question dispatched: %+v", dispatcher.calls)
	}
	if len(h.client.textSent) == 0 || !strings.Contains(h.client.textSent[0].Text, "查进度") {
		t.Fatalf("reply = %+v", h.client.textSent)
	}
}
