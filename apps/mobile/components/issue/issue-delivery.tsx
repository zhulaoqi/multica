import { Pressable, View } from "react-native";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Text } from "@/components/ui/text";
import { api } from "@/data/api";
import { issueDeliveryOptions } from "@/data/queries/issues";
import { issueKeys } from "@/data/queries/issue-keys";
import { useWorkspaceStore } from "@/data/workspace-store";
import { useT } from "@/lib/i18n";

export function IssueDelivery({ issueId }: { issueId: string }) {
  const wsId = useWorkspaceStore((s) => s.currentWorkspaceId);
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
    <View className="px-4 pb-4 gap-2">
      {failed ? (
        <View className="gap-2">
          <Text className="text-sm">{t("delivery.not_started")}</Text>
          {data.failure_reason ? (
            <Text className="text-sm text-muted-foreground">{data.failure_reason}</Text>
          ) : null}
          <Pressable onPress={() => retry.mutate()} disabled={retry.isPending}>
            <Text className="text-sm text-primary">{t("delivery.retry")}</Text>
          </Pressable>
        </View>
      ) : null}
      {digest.length > 0 ? (
        <View className="gap-1">
          <Text className="text-sm font-medium">{t("delivery.digest")}</Text>
          {data.digest_status === "needs_review" ? (
            <Text className="text-sm text-muted-foreground">
              {t("delivery.digest_needs_review")} · {t("delivery.digest_read_original")}
            </Text>
          ) : null}
          {digest.map((entry, index) => (
            <Text key={`${entry.kind}-${index}`} className="text-sm">
              {entry.text}
              {entry.source_ids.length > 0 ? `  ${entry.source_ids[0].slice(0, 8)}` : ""}
            </Text>
          ))}
        </View>
      ) : null}
    </View>
  );
}
