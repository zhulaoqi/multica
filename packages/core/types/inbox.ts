import type { IssuePriority, IssueStatus } from "./issue";

export type InboxSeverity = "action_required" | "attention" | "info";

export type InboxItemType =
  | "issue_assigned"
  | "issue_subscribed"
  | "unassigned"
  | "assignee_changed"
  | "status_changed"
  | "priority_changed"
  | "start_date_changed"
  | "due_date_changed"
  | "new_comment"
  | "mentioned"
  | "review_requested"
  | "task_completed"
  | "task_failed"
  | "agent_blocked"
  | "agent_completed"
  | "reaction_added"
  | "quick_create_done"
  | "quick_create_failed"
  // Quick create whose outcome could not be verified. Distinct from
  // quick_create_failed because it must NOT be rendered with failure framing:
  // the issue may actually have been created.
  | "quick_create_unconfirmed"
  // System notifications are intentionally issue-less. Keep them in the
  // same Inbox model so read/archive/realtime behavior remains consistent.
  | "autopilot_paused"
  | "autopilot_quota_exceeded"
  // Sub-issues of an issue assigned to the recipient closed (the child_done
  // system rule notifies a member assignee instead of waking an agent).
  | "children_done"
  // A dispatch to a department reached review or done; the requester gets one
  // item per dispatch, linked to the root issue.
  | "dispatch_completed"
  // The department's squad leader failed for good before delivering; the
  // requester gets one action-required item so a stall is not silent.
  | "dispatch_failed"
  // A squad leader exhausted its runs without delivering; the department lead
  // gets an action-required item so the stall is visible without reading runs.
  | "squad_leader_failed"
  // A running agent asked this member a structured question ("attention
  // ask"). Answering it wakes the agent with the decision. The row is
  // deliberately issue-less so a newer notification on the same issue cannot
  // mask it; the card links back through details.issue_id.
  | "agent_attention";

/** Terminal-or-open lifecycle of an agent's HITL attention request. */
export type AttentionRequestStatus =
  | "open"
  | "answered"
  | "timed_out"
  | "cancelled";

export interface AttentionRequest {
  id: string;
  workspace_id: string;
  issue_id: string;
  task_id: string;
  agent_id: string;
  recipient_id: string;
  question: string;
  options: string[];
  status: AttentionRequestStatus;
  answer?: string | null;
  answered_by?: string | null;
  expires_at: string;
  created_at: string;
  updated_at: string;
  answered_at?: string | null;
  timed_out_at?: string | null;
  cancelled_at?: string | null;
}

/**
 * One workspace's unread inbox count in the cross-workspace summary
 * (`GET /api/inbox/unread-summary`). The sidebar uses this to light a dot on
 * the workspace switcher when a workspace OTHER than the active one has
 * unread items.
 */
export interface InboxWorkspaceUnread {
  workspace_id: string;
  count: number;
}

export interface InboxItem {
  id: string;
  workspace_id: string;
  recipient_type: "member" | "agent";
  recipient_id: string;
  actor_type: "member" | "agent" | "system" | null;
  actor_id: string | null;
  type: InboxItemType;
  severity: InboxSeverity;
  issue_id: string | null;
  title: string;
  body: string | null;
  issue_status: IssueStatus | null;
  /**
   * Current priority of the linked issue. Optional so an installed Desktop
   * client remains compatible with an older backend that predates this Inbox
   * projection; null also covers notifications without a linked issue.
   */
  issue_priority?: IssuePriority | null;
  read: boolean;
  archived: boolean;
  created_at: string;
  details: Record<string, string> | null;
}


export interface ArchivedInboxPage {
  items: InboxItem[];
  nextCursor: string | null;
  hasMore: boolean;
}

export interface ArchivedInboxFacets {
  statuses: Record<string, number>;
  priorities: Record<string, number>;
  actors: Record<string, number>;
  unreadCount: number;
}
