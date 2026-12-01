"use client";

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { toast } from "sonner";
import { ApiError } from "@multica/core/api";
import { attentionRequestOptions } from "@multica/core/inbox/queries";
import { useAnswerAttention } from "@multica/core/inbox/mutations";
import type { InboxItem } from "@multica/core/types";
import { Button } from "@multica/ui/components/ui/button";
import { Textarea } from "@multica/ui/components/ui/textarea";
import { useT } from "../../i18n";

function formatDeadline(value: string | undefined): string {
  if (!value) return "";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "";
  return new Intl.DateTimeFormat(undefined, {
    dateStyle: "medium",
    timeStyle: "short",
  }).format(date);
}

function parseOptions(raw: string | undefined): string[] {
  if (!raw) return [];
  try {
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return parsed.filter((option): option is string => typeof option === "string");
  } catch {
    return [];
  }
}

/**
 * The human side of a HITL attention request: a running agent asked a
 * question, the member answers here, and the answer wakes the agent with a new
 * run. The card reads the live request so a settled or expired row can never
 * render answer controls after a reload.
 */
export function AttentionRequestCard({ item }: { item: InboxItem }) {
  const { t } = useT("inbox");
  const details = item.details ?? {};
  const attentionId = details.attention_id ?? "";
  const { data } = useQuery(attentionRequestOptions(attentionId));
  const answerMutation = useAnswerAttention();
  const [freeAnswer, setFreeAnswer] = useState("");

  const status = data?.status ?? "open";
  const question = data?.question ?? details.question ?? item.body ?? "";
  const options = data?.options ?? parseOptions(details.options);
  const expiresAt = data?.expires_at ?? details.expires_at;
  const agentName = details.agent_name ?? "";
  const expired =
    status === "open" && !!expiresAt
      ? new Date(expiresAt).getTime() <= Date.now()
      : false;
  const canAnswer = status === "open" && !expired && !!attentionId;
  const pending = answerMutation.isPending;

  const submit = (candidate: string) => {
    const answer = candidate.trim();
    if (!answer || !attentionId || pending) return;
    answerMutation.mutate(
      { id: attentionId, answer },
      {
        onSuccess: () => toast.success(t(($) => $.toasts.answer_sent)),
        onError: (error) => {
          if (error instanceof ApiError && error.status === 409) {
            toast.error(t(($) => $.errors.attention_not_open));
            return;
          }
          toast.error(
            error instanceof Error && error.message
              ? error.message
              : t(($) => $.errors.answer_attention_failed),
          );
        },
      },
    );
  };

  return (
    <div className="mt-4 rounded-md border bg-muted/30 p-4">
      {agentName && (
        <p className="text-caption font-medium text-muted-foreground">
          {t(($) => $.attention.question_from, { agent: agentName })}
        </p>
      )}
      <p className="mt-2 whitespace-pre-wrap text-body leading-relaxed text-foreground">
        {question}
      </p>
      {canAnswer && expiresAt && (
        <p className="mt-1 text-caption text-muted-foreground">
          {t(($) => $.attention.deadline, {
            time: formatDeadline(expiresAt),
          })}
        </p>
      )}

      {canAnswer ? (
        options.length > 0 ? (
          <div className="mt-3 flex flex-wrap gap-2">
            {options.map((option) => (
              <Button
                key={option}
                size="sm"
                variant="outline"
                disabled={pending}
                onClick={() => submit(option)}
              >
                {option}
              </Button>
            ))}
          </div>
        ) : (
          <div className="mt-3 space-y-2">
            <Textarea
              value={freeAnswer}
              onChange={(event) => setFreeAnswer(event.target.value)}
              placeholder={t(($) => $.attention.answer_placeholder)}
              rows={3}
              disabled={pending}
            />
            <Button
              size="sm"
              disabled={pending || !freeAnswer.trim()}
              onClick={() => submit(freeAnswer)}
            >
              {t(($) => $.attention.submit)}
            </Button>
          </div>
        )
      ) : (
        <p className="mt-3 text-body text-muted-foreground">
          {status === "answered"
            ? t(($) => $.attention.answered, {
                answer: data?.answer ?? "",
              })
            : status === "cancelled"
              ? t(($) => $.attention.cancelled)
              : t(($) => $.attention.timed_out)}
        </p>
      )}
    </div>
  );
}
