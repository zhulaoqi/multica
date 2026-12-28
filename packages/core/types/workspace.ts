export type MemberRole = "owner" | "admin" | "member";

export interface WorkspaceRepo {
  url: string;
  description?: string;
}

export interface Workspace {
  id: string;
  name: string;
  slug: string;
  description: string | null;
  context: string | null;
  settings: Record<string, unknown>;
  repos: WorkspaceRepo[];
  issue_prefix: string;
  avatar_url: string | null;
  /**
   * Owning department, or null for a legacy flat workspace where every member
   * row has access. Department projects only admit members placed inside the
   * unit's subtree. Optional because cached payloads from older clients omit
   * it; treat `undefined` exactly like null.
   */
  org_unit_id?: string | null;
  /**
   * The company's single organization workspace: it owns the department tree,
   * every agent, and dispatched work. Every other workspace is a project.
   */
  is_organization?: boolean;
  /**
   * Whether the requesting user may open this workspace's admin side. Members
   * without it work in the C-end and in project content only. Older servers
   * omit it; `undefined` then keeps the legacy admin access rather than
   * locking department leads out, so only an explicit false blocks.
   */
  viewer_can_manage?: boolean;
  created_at: string;
  updated_at: string;
}

/** One department a caller may create a project for. */
export interface WorkspaceDepartmentOption {
  source_workspace_id: string;
  source_workspace_name: string;
  unit_id: string;
  /** Full department path, e.g. "研发部 / 平台组". */
  path: string;
}

/** What the create-project screen may offer the caller. */
export interface WorkspaceCreateOptions {
  can_create: boolean;
  /** Operators may create a project without a department; nobody else can. */
  can_create_unassigned: boolean;
  departments: WorkspaceDepartmentOption[];
}

/** One directory colleague a department project may pull in. */
export interface ProjectMemberCandidate {
  user_id: string;
  name: string;
  email: string;
  avatar_url: string | null;
  org_unit_id: string | null;
  path: string;
  in_project: boolean;
}

/**
 * One MCP server in the workspace's library.
 *
 * This is the WHOLE read shape: the stored configuration is write-only, so
 * urls, commands, headers, and env never leave the server for any role. UI
 * that needs to change an entry sends a replacement rather than editing what
 * it read back.
 *
 * `enabled` is only present on an AGENT's assignment list, where it is the
 * per-agent toggle; the workspace library listing has no binding to report.
 */
export interface WorkspaceMcpServer {
  id: string;
  workspace_id: string;
  name: string;
  transport: string;
  enabled?: boolean;
  /** Set when a project projection is showing an MCP server from its organization source. */
  inherited?: boolean;
  /**
   * Live agents the entry is assigned to. Only the workspace library listing
   * carries it, and servers older than this field omit it.
   */
  agent_count?: number;
  created_at: string;
  updated_at: string;
}

export interface Member {
  id: string;
  workspace_id: string;
  user_id: string;
  role: MemberRole;
  created_at: string;
}

export interface User {
  id: string;
  name: string;
  email: string;
  avatar_url: string | null;
  onboarded_at: string | null;
  /**
   * JSONB payload from the server. Typed as `unknown` here so this module
   * stays independent of the questionnaire shape — the onboarding views
   * cast into `Partial<QuestionnaireAnswers>` when reading. Server always
   * returns an object (defaults to `{}`), never null.
   */
  onboarding_questionnaire: Record<string, unknown>;
  /** Preferred UI language. null means "follow client/system". */
  language: string | null;
  /**
   * Free-form self-description (role, stack, preferences). Injected into
   * the agent brief so coding agents have cheap, durable context about
   * who is requesting the work. Server always returns a string —
   * NOT NULL DEFAULT '' at the column level, empty when unset.
   */
  profile_description: string;
  /** Pinned IANA tz; null means "use browser-detected tz at render time". */
  timezone: string | null;
  /**
   * Newest release whose What's new highlights the user has dismissed.
   * null = never dismissed; undefined = the server predates read tracking,
   * so the client must not auto-open the card (it would reappear forever).
   */
  whats_new_seen_version?: string | null;
  /**
   * True only on `/api/me` for the developer account's own session. Gates
   * the platform console (`/admin`); never true for a normal member.
   */
  is_operator: boolean;
  created_at: string;
  updated_at: string;
}

export interface MemberWithUser {
  id: string;
  workspace_id: string;
  user_id: string;
  role: MemberRole;
  created_at: string;
  name: string;
  email: string;
  avatar_url: string | null;
  /** Department placement; null/undefined when unplaced or from an older server. */
  org_unit_id?: string | null;
  /**
   * True for the owning department's lead. The server promotes that person to
   * owner, so this only matters if their stored role drifted. Defaults false.
   */
  is_org_lead?: boolean;
  /**
   * True on the synthetic row returned to a lead above the project owner.
   * They may use the project without holding a member row; `id` is empty.
   */
  implicit_access?: boolean;
}

export interface Invitation {
  id: string;
  workspace_id: string;
  inviter_id: string;
  invitee_email: string;
  invitee_user_id: string | null;
  role: MemberRole;
  status: "pending" | "accepted" | "declined" | "expired";
  created_at: string;
  updated_at: string;
  expires_at: string;
  inviter_name?: string;
  inviter_email?: string;
  workspace_name?: string;
}

export interface ShareLink {
  id: string;
  workspace_id: string;
  code: string;
  created_by: string;
  role: MemberRole;
  expires_at: string | null;
  max_uses: number | null;
  use_count: number;
  is_active: boolean;
  created_at: string;
  creator_name?: string;
  creator_email?: string;
}

export interface ShareLinkInfo {
  workspace_name: string;
  workspace_slug: string;
  creator_name?: string;
  role: MemberRole;
}
