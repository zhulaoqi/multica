"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { issueDeliveryOptions, issueKeys } from "@multica/core/issues/queries";
import { Button } from "@multica/ui/components/ui/button";
import { useT } from "../../i18n";

export function IssueDeliveryPanel({
  wsId,
  issueId,
}: {
  wsId: string;
  issueId: string;
}) {
  const { t } = useT("issues");
  const qc = useQueryClient();
  const { data } = useQuery(issueDeliveryOptions(wsId, issueId));
  const retry = useMutation({
    mutationFn: () => api.retryIssueDelivery(issueId),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: issueKeys.detail(wsId, issueId) });
    },
  });
  if (!data) return null;
  const failed = data.status === "failed";
  const digest = data.digest ?? [];
  if (!failed && digest.length === 0) return null;
  return (
    <div className="mt-4 flex flex-col gap-2">
      {failed ? (
        <div className="flex items-center gap-2 text-sm">
          <span>{t(($) => $.delivery.not_started)}</span>
          {data.failure_reason ? (
            <span className="text-muted-foreground">{data.failure_reason}</span>
          ) : null}
          <Button size="sm" variant="outline" onClick={() => retry.mutate()} disabled={retry.isPending}>
            {t(($) => $.delivery.retry)}
          </Button>
        </div>
      ) : null}
      {digest.length > 0 ? (
        <div className="flex flex-col gap-1 text-sm">
          <div className="font-medium">{t(($) => $.delivery.digest)}</div>
          {data.digest_status === "needs_review" ? (
            <div className="text-muted-foreground">
              {t(($) => $.delivery.digest_needs_review)} · {t(($) => $.delivery.digest_read_original)}
            </div>
          ) : null}
          <ul className="flex flex-col gap-1">
            {digest.map((entry, index) => (
              <li key={`${entry.kind}-${index}`}>
                <span>{entry.text}</span>
                {entry.source_ids.map((sourceId) => (
                  <a key={sourceId} href={`#comment-${sourceId}`} className="ml-2 text-muted-foreground underline">
                    {sourceId.slice(0, 8)}
                  </a>
                ))}
              </li>
            ))}
          </ul>
        </div>
      ) : null}
    </div>
  );
}
