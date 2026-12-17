import React from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import type { Agent } from "@multica/core/types";
import type { AgentActivity } from "@multica/core/agents";
import type { SupportedLocale } from "@multica/core/i18n";
import { renderWithI18n } from "../../test/i18n";
import { NavigationProvider, type NavigationAdapter } from "../../navigation";
import { AgentsPage } from "./agents-page";

// These tests pin the `listReady` render gate (MUL-4511): the Agents list must
// not paint real rows until the auxiliary queries the active sort field /
// filter depends on have landed, or it sorts on placeholder values
// (lastActiveDays null→Infinity, runCount 0) and visibly re-orders when each
// query resolves. The gate waits per need — nothing for name/created,
// run-counts for runs, activity + run-counts for the default lastActive,
// presence when an availability filter is active — and never blocks the empty
// state on those queries.

const mocks = vi.hoisted(() => ({
  agents: [] as Agent[],
  agentsLoading: false,
  runCounts: [] as Array<{ agent_id: string; run_count: number }>,
  runCountsPending: false,
  isProject: false,
  members: [] as Array<{
    user_id: string;
    role: string;
    name?: string;
    email?: string;
  }>,
  // Org tree decides whether the caller may open the full agent list.
  // Defaults to a caller who manages a department so the legacy scope
  // behavior (all agents visible) is what most tests here pin.
  orgTree: {
    units: [] as Array<{
      id: string;
      can_manage: boolean;
      name?: string;
      parent_id?: string;
      lead_user_id?: string;
      position?: number;
    }>,
    members: [] as Array<{
      user_id: string;
      unit_id: string;
      name?: string;
      email?: string;
      avatar_url?: string | null;
      in_project?: boolean;
    }>,
  },
  activity: {
    byAgent: new Map<string, AgentActivity>(),
    loading: false,
  },
  presence: {
    byAgent: new Map<string, unknown>(),
    loading: false,
  },
  viewState: {
    scope: "all",
    scopeTouched: true,
    sortField: "lastActive" as string,
    sortDirection: "desc" as string,
    hiddenColumns: ["created"] as string[],
    filters: {
      availability: [] as string[],
      runtimes: [] as string[],
      owners: [] as string[],
      models: [] as string[],
      access: [] as string[],
    },
    search: "",
    setSearch: vi.fn(),
    setScope: vi.fn(),
    toggleSort: vi.fn(),
    setSortField: vi.fn(),
    setSortDirection: vi.fn(),
    toggleColumn: vi.fn(),
    toggleFilter: vi.fn(),
    clearFilters: vi.fn(),
  },
}));

vi.mock("@tanstack/react-query", () => ({
  useQuery: (options: { queryKey?: readonly unknown[] }) => {
    const key = options.queryKey?.[0];
    if (key === "agents") {
      return {
        data: mocks.agents,
        isLoading: mocks.agentsLoading,
        error: null,
        refetch: vi.fn(),
      };
    }
    if (key === "agent-run-counts") {
      return { data: mocks.runCounts, isPending: mocks.runCountsPending };
    }
    if (key === "org") {
      return { data: mocks.orgTree };
    }
    if (key === "members") {
      return { data: mocks.members, isLoading: false, isSuccess: true };
    }
    return { data: [], isLoading: false, isPending: false, isSuccess: true };
  },
  useQueryClient: () => ({ invalidateQueries: vi.fn() }),
}));

// The list virtualizes; render every row so DOM order reflects sort order.
vi.mock("@tanstack/react-virtual", () => ({
  useVirtualizer: ({ count }: { count: number }) => ({
    getVirtualItems: () =>
      Array.from({ length: count }, (_, index) => ({
        index,
        key: index,
        start: index * 64,
        end: (index + 1) * 64,
        size: 64,
      })),
    getTotalSize: () => count * 64,
  }),
}));

vi.mock("sonner", () => ({
  toast: { success: vi.fn(), error: vi.fn() },
}));

vi.mock("@multica/core/agents", () => ({
  isAgentRuntimeBound: (agent: { runtime_id: string; runtime_bound?: boolean }) =>
    agent.runtime_bound !== false && agent.runtime_id.length > 0,
  agentRunCounts30dOptions: () => ({ queryKey: ["agent-run-counts"] }),
  useWorkspaceActivityMap: () => mocks.activity,
  useWorkspacePresenceMap: () => mocks.presence,
  VISIBILITY_TOOLTIP: { private: "Private", workspace: "Workspace" },
  effectiveAccessScope: (pm: unknown, it: unknown) => {
    if (pm !== "public_to") return "owner-only";
    if ((Array.isArray(it) ? it : []).some((t) => (t as {target_type?: string})?.target_type === "workspace")) return "workspace";
    return "specific-people";
  },
  ALL_ACCESS_SCOPES: ["workspace", "specific-people", "owner-only"],
}));

vi.mock("@multica/core/agents/stores", () => ({
  useAgentsViewStore: (selector: (state: unknown) => unknown) =>
    selector(mocks.viewState),
  AGENT_DEFAULT_HIDDEN_COLUMNS: ["created"],
  AGENT_SCOPES: ["mine", "team", "all", "archived"],
}));

vi.mock("@multica/core/api", () => ({
  api: { archiveAgent: vi.fn(), restoreAgent: vi.fn(), addProjectMember: vi.fn() },
}));

vi.mock("@multica/core/auth", () => ({
  useAuthStore: (selector: (state: unknown) => unknown) =>
    selector({ user: { id: "user-1" } }),
}));

vi.mock("@multica/core/hooks", () => ({
  useWorkspaceId: () => "workspace-1",
}));

vi.mock("@multica/core/workspace/hooks", () => ({
  useOrganizationContext: () => ({
    organization: mocks.isProject ? { id: "org-ws", slug: "org" } : null,
    isOrganization: false,
    isProject: mocks.isProject,
  }),
}));

vi.mock("./add-from-organization-dialog", () => ({
  AddFromOrganizationDialog: ({ open }: { open: boolean }) =>
    open ? <div data-testid="add-from-organization" /> : null,
}));

vi.mock("@multica/core/paths", () => ({
  useCurrentWorkspace: () => ({ id: "workspace-1", name: "AIHUB" }),
  useWorkspacePaths: () => ({
    newAgent: () => "/test-workspace/agents/new",
    newAgentManual: () => "/test-workspace/agents/new/manual",
    agentDetail: (id: string) => `/test-workspace/agents/${id}`,
    memberDetail: (id: string) => `/test-workspace/members/${id}`,
    chatWithAgent: (id: string) => `/test-workspace/chat?agent=${id}`,
    runtimes: () => "/test-workspace/runtimes",
  }),
}));

vi.mock("@multica/core/workspace/queries", () => ({
  agentListOptions: () => ({ queryKey: ["agents"] }),
  memberListOptions: () => ({ queryKey: ["members"] }),
  orgTreeOptions: () => ({ queryKey: ["org"] }),
  workspaceKeys: {
    agents: (wsId: string) => ["agents", wsId],
    members: (wsId: string) => ["members", wsId],
    org: (wsId: string) => ["org", wsId],
  },
}));

vi.mock("@multica/core/runtimes", () => ({
  runtimeListOptions: () => ({ queryKey: ["runtimes"] }),
}));

// View-layer children with heavy / portal deps — stub to keep the test focused
// on the gate, not on avatars, row menus, the filter/display menus, or
// tooltip portals.
vi.mock("../../common/actor-avatar", () => ({ ActorAvatar: () => null }));
vi.mock("./agent-row-actions", () => ({ AgentRowActions: () => null }));
vi.mock("./agent-list-toolbar", () => ({
  AgentListFilterMenu: () => <div data-testid="agent-list-filter" />,
  countActiveFilterDimensions: (filters: Record<string, unknown[]>) =>
    Object.values(filters).filter((values) => values.length > 0).length,
}));
vi.mock("../presence", () => ({ availabilityConfig: {} }));
vi.mock("@multica/ui/components/ui/skeleton", () => ({
  Skeleton: (props: Record<string, unknown>) => (
    <div data-testid="skeleton" {...props} />
  ),
}));
vi.mock("@multica/ui/components/ui/tooltip", () => ({
  Tooltip: ({ children }: { children: React.ReactNode }) => <>{children}</>,
  TooltipTrigger: ({ render }: { render: React.ReactNode }) => <>{render}</>,
  TooltipContent: ({ children }: { children: React.ReactNode }) => (
    <div role="tooltip">{children}</div>
  ),
}));

const BASE_AGENT: Agent = {
  id: "agent-base",
  workspace_id: "workspace-1",
  runtime_id: "runtime-1",
  name: "Base Agent",
  description: "",
  instructions: "",
  avatar_url: null,
  runtime_mode: "cloud",
  runtime_config: {},
  custom_args: [],
  visibility: "workspace",
  permission_mode: "private",
  invocation_targets: [],
  status: "idle",
  max_concurrent_tasks: 1,
  model: "claude",
  owner_id: "user-1",
  skills: [],
  created_at: "2026-06-01T00:00:00Z",
  updated_at: "2026-06-01T00:00:00Z",
  archived_at: null,
  archived_by: null,
};

function makeAgent(over: Partial<Agent>): Agent {
  return { ...BASE_AGENT, ...over };
}

// Build a 30-bucket activity series whose most-recent bucket with runs is
// `daysAgo` days back — `lastActiveDaysAgo` reads exactly this.
function activityLastActive(daysAgo: number): AgentActivity {
  const buckets = Array.from({ length: 30 }, () => ({ total: 0, failed: 0, completed: 0, cancelled: 0 }));
  buckets[29 - daysAgo] = { total: 1, failed: 0, completed: 1, cancelled: 0 };
  return { buckets, daysSinceCreated: 30 };
}

const ALPHA = makeAgent({ id: "a-alpha", name: "Alpha Agent" });
const BETA = makeAgent({ id: "a-beta", name: "Beta Agent" });

function makeAdapter(
  overrides: Partial<NavigationAdapter> = {},
): NavigationAdapter {
  return {
    push: vi.fn(),
    replace: vi.fn(),
    back: vi.fn(),
    pathname: "/test-workspace/agents",
    searchParams: new URLSearchParams(),
    hash: "",
    getShareableUrl: (p) => p,
    ...overrides,
  };
}

function renderPage(locale?: SupportedLocale) {
  const adapter = makeAdapter();
  renderWithI18n(
    <NavigationProvider value={adapter}>
      <AgentsPage />
    </NavigationProvider>,
    { locale },
  );
  return adapter;
}

/** Beta before Alpha in document order? */
function betaPrecedesAlpha(): boolean {
  const alpha = screen.getByText("Alpha Agent");
  const beta = screen.getByText("Beta Agent");
  return Boolean(
    beta.compareDocumentPosition(alpha) & Node.DOCUMENT_POSITION_FOLLOWING,
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.agents = [ALPHA, BETA];
  mocks.agentsLoading = false;
  mocks.orgTree = { units: [{ id: "unit-a", can_manage: true }], members: [] };
  mocks.viewState.scopeTouched = true;
  mocks.runCounts = [];
  mocks.runCountsPending = false;
  mocks.isProject = false;
  mocks.members = [];
  mocks.activity = { byAgent: new Map(), loading: false };
  mocks.presence = { byAgent: new Map(), loading: false };
  mocks.viewState.scope = "all";
  mocks.viewState.sortField = "lastActive";
  mocks.viewState.sortDirection = "desc";
  mocks.viewState.hiddenColumns = ["created"];
  mocks.viewState.search = "";
  mocks.viewState.filters = {
    availability: [],
    runtimes: [],
    owners: [],
    models: [],
    access: [],
  };
});

describe("AgentsPage listReady gate", () => {
  it("shows only a skeleton (no real rows) while lastActive deps are pending", () => {
    // Default lastActive sort depends on activity + run-counts.
    mocks.activity = { byAgent: new Map(), loading: true };
    mocks.runCountsPending = true;

    renderPage();

    expect(screen.queryByText("Alpha Agent")).not.toBeInTheDocument();
    expect(screen.queryByText("Beta Agent")).not.toBeInTheDocument();
    expect(screen.getAllByTestId("skeleton").length).toBeGreaterThan(0);
  });

  it("renders rows in the resolved lastActive order once deps land", () => {
    // Alpha active 5d ago, Beta active today → lastActive desc puts Beta first,
    // the opposite of the name-order fallback the ungated list would show.
    mocks.activity = {
      byAgent: new Map<string, AgentActivity>([
        [ALPHA.id, activityLastActive(5)],
        [BETA.id, activityLastActive(0)],
      ]),
      loading: false,
    };
    mocks.runCounts = [
      { agent_id: ALPHA.id, run_count: 0 },
      { agent_id: BETA.id, run_count: 0 },
    ];
    mocks.runCountsPending = false;

    renderPage();

    expect(screen.getByText("Alpha Agent")).toBeInTheDocument();
    expect(screen.getByText("Beta Agent")).toBeInTheDocument();
    expect(betaPrecedesAlpha()).toBe(true);
  });

  it("renders rows immediately for name sort without waiting on activity/run-counts", () => {
    mocks.viewState.sortField = "name";
    mocks.viewState.sortDirection = "asc";
    // Auxiliary queries are still in flight — name sort must not wait on them.
    mocks.activity = { byAgent: new Map(), loading: true };
    mocks.runCountsPending = true;
    mocks.presence = { byAgent: new Map(), loading: true };

    renderPage();

    expect(screen.getByText("Alpha Agent")).toBeInTheDocument();
    expect(screen.getByText("Beta Agent")).toBeInTheDocument();
    // name asc → Alpha before Beta.
    expect(betaPrecedesAlpha()).toBe(false);
  });

  it("shows a skeleton (not a false empty/false result) while an availability filter waits on presence", () => {
    // Availability filter needs presence; sort by name so ONLY presence gates.
    // Ungated, presence-null rows would all be filtered out → a false "no
    // matches" state. Gated, we hold on a skeleton instead.
    mocks.viewState.sortField = "name";
    mocks.viewState.filters.availability = ["online"];
    mocks.presence = { byAgent: new Map(), loading: true };

    renderPage();

    expect(screen.queryByText("Alpha Agent")).not.toBeInTheDocument();
    expect(screen.queryByText("Beta Agent")).not.toBeInTheDocument();
    expect(screen.getAllByTestId("skeleton").length).toBeGreaterThan(0);
  });

  it("keeps the header tools above the skeleton while the agent list loads", () => {
    // Tools that only mount once rows land shift the page mid-navigation
    // (MUL-8337).
    mocks.agents = [];
    mocks.agentsLoading = true;

    renderPage();

    const header = screen.getByRole("banner");
    expect(within(header).getByTestId("agent-list-filter")).toBeInTheDocument();
    expect(screen.getAllByTestId("skeleton").length).toBeGreaterThan(0);
    expect(
      screen.queryByRole("heading", { name: "Hire your first AI teammate" }),
    ).not.toBeInTheDocument();
  });

  it("introduces agents without blocking on auxiliary queries when there are none", () => {
    mocks.agents = [];
    // All auxiliary queries pending — the empty state must not wait on them.
    mocks.activity = { byAgent: new Map(), loading: true };
    mocks.runCountsPending = true;
    mocks.presence = { byAgent: new Map(), loading: true };

    renderPage();

    const intro = screen.getByRole("region", { name: "Hire your first AI teammate" });
    expect(within(intro).getByRole("button", { name: "New agent" })).toBeInTheDocument();
    expect(within(intro).getByRole("link", { name: /Read the docs/ })).toHaveAttribute(
      "href",
      "/docs/agents",
    );
    const steps = within(intro).getByRole("list", { name: "Setup steps" });
    expect(within(steps).getByRole("link", { name: "Connect" })).toHaveAttribute(
      "href",
      "/test-workspace/runtimes",
    );
    expect(screen.queryByTestId("skeleton")).not.toBeInTheDocument();
  });
});

describe("AgentsPage header", () => {
  it("titles the page with the scope and switches scope from its menu", () => {
    renderPage();

    const header = screen.getByRole("banner");
    const title = within(header).getByRole("heading", { level: 1 });
    expect(title).toHaveTextContent("All agents");
    expect(within(header).queryByText(/\d/)).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Learn more/ })).not.toBeInTheDocument();

    fireEvent.click(within(title).getByRole("button"));
    const options = screen.getAllByRole("menuitemradio");
    expect(options.map((option) => option.textContent)).toEqual([
      "My agents2",
      "Team agents2",
      "All agents2",
      "Archived agents0",
    ]);
    fireEvent.click(options[0]!);
    expect(mocks.viewState.setScope).toHaveBeenCalledWith("mine");
  });

  it("localizes the scope title", () => {
    mocks.viewState.scope = "archived";
    renderPage("fr");

    expect(
      within(screen.getByRole("banner")).getByRole("heading", { level: 1 }),
    ).toHaveTextContent("Agents archivés");
  });

  it("shows plain members only their own agents, without the all-agents scope", () => {
    // user-1 owns Alpha and Beta; Gamma belongs to someone else.
    mocks.agents = [
      ALPHA,
      makeAgent({ id: "a-gamma", name: "Gamma Agent", owner_id: "user-2" }),
    ];
    // Not a workspace admin and leads no department.
    mocks.orgTree = { units: [{ id: "unit-a", can_manage: false }], members: [] };
    renderPage();

    const header = screen.getByRole("banner");
    const title = within(header).getByRole("heading", { level: 1 });
    // The store still holds "all" from a previous session; members fall back.
    expect(title).toHaveTextContent("My agents");
    expect(screen.getByText("Alpha Agent")).toBeInTheDocument();
    expect(screen.queryByText("Gamma Agent")).not.toBeInTheDocument();

    fireEvent.click(within(title).getByRole("button"));
    const options = screen.getAllByRole("menuitemradio");
    expect(options.map((option) => option.textContent)).toEqual([
      "My agents1",
      "Archived agents0",
    ]);
  });

  it("offers Reset only while a filter narrows the list", () => {
    renderPage();
    expect(screen.queryByRole("button", { name: "Reset" })).not.toBeInTheDocument();
  });

  it("resets the filters", () => {
    mocks.viewState.filters.access = ["workspace"];
    renderPage();

    fireEvent.click(screen.getByRole("button", { name: "Reset" }));
    expect(mocks.viewState.clearFilters).toHaveBeenCalled();
  });

  it("puts display and create on the right, with create opening the new-agent flow", () => {
    const adapter = renderPage();

    const header = screen.getByRole("banner");
    expect(
      within(header).getByRole("button", { name: "Display settings" }),
    ).toBeInTheDocument();
    fireEvent.click(within(header).getByRole("button", { name: "New agent" }));
    expect(adapter.push).toHaveBeenCalledWith("/test-workspace/agents/new");
  });

  it("lets a project manager add organization agents instead of creating one", () => {
    mocks.isProject = true;
    mocks.members = [{ user_id: "user-1", role: "admin" }];
    const adapter = renderPage();

    const header = screen.getByRole("banner");
    expect(within(header).queryByRole("button", { name: "New agent" })).toBeNull();
    fireEvent.click(within(header).getByRole("button", { name: "Add from organization" }));
    expect(screen.getByTestId("add-from-organization")).toBeInTheDocument();
    expect(adapter.push).not.toHaveBeenCalled();
  });

  it("hides creation from a plain project member", () => {
    mocks.isProject = true;
    renderPage();

    const header = screen.getByRole("banner");
    expect(within(header).queryByRole("button", { name: "New agent" })).toBeNull();
    expect(within(header).queryByRole("button", { name: "Add from organization" })).toBeNull();
  });
});

describe("AgentsPage search (MUL-8490)", () => {
  it("opens the search from an icon beside the filter and writes the query to the store", () => {
    renderPage();
    const header = screen.getByRole("banner");
    expect(within(header).queryByRole("textbox")).not.toBeInTheDocument();

    fireEvent.click(within(header).getByRole("button", { name: "Search agents" }));
    const field = within(header).getByRole("textbox", { name: "Search agents" });
    expect(field).toHaveFocus();

    fireEvent.change(field, { target: { value: "beta" } });
    expect(mocks.viewState.setSearch).toHaveBeenCalledWith("beta");
  });

  it("narrows the list by the store's query, so it is still applied on return", () => {
    mocks.viewState.sortField = "name";
    mocks.viewState.search = "beta";

    renderPage();

    expect(screen.getByRole("textbox", { name: "Search agents" })).toHaveValue("beta");
    expect(screen.getByText("Beta Agent")).toBeInTheDocument();
    expect(screen.queryByText("Alpha Agent")).not.toBeInTheDocument();
  });

  it("names the query when nothing matches", () => {
    mocks.viewState.sortField = "name";
    mocks.viewState.search = "zeta";

    renderPage();

    expect(screen.getByText('No agents match "zeta".')).toBeInTheDocument();
  });

  it("clears the search together with the filters on Reset", () => {
    mocks.viewState.search = "beta";
    renderPage();

    fireEvent.click(screen.getByRole("button", { name: "Reset" }));
    expect(mocks.viewState.clearFilters).toHaveBeenCalled();
    expect(mocks.viewState.setSearch).toHaveBeenCalledWith("");
  });
});

describe("AgentsPage model column (GitHub #9500)", () => {
  it("renders the model column by default", () => {
    mocks.viewState.sortField = "name";

    renderPage();

    expect(screen.getByText("Model")).toBeInTheDocument();
    expect(screen.getAllByText("claude").length).toBeGreaterThan(0);
  });
});

describe("AgentsPage team scope", () => {
  const TEAMMATE_AGENT = makeAgent({
    id: "a-team",
    name: "Team Agent",
    owner_id: "user-2",
  });
  const OUTSIDER_AGENT = makeAgent({
    id: "a-out",
    name: "Outsider Agent",
    owner_id: "user-3",
  });

  function renderAsLead() {
    mocks.orgTree = {
      units: [{ id: "unit-a", can_manage: true }],
      members: [
        { user_id: "user-1", unit_id: "unit-a" },
        { user_id: "user-2", unit_id: "unit-a" },
      ],
    };
    mocks.agents = [ALPHA, TEAMMATE_AGENT, OUTSIDER_AGENT];
    mocks.viewState.sortField = "name";
    mocks.viewState.scope = "mine";
  }

  it("defaults a department lead to their team's agents", () => {
    renderAsLead();
    mocks.viewState.scopeTouched = false;

    renderPage();

    expect(
      screen.getByRole("heading", { name: "Team agents", level: 1 }),
    ).toBeInTheDocument();
    expect(screen.getByText("Alpha Agent")).toBeInTheDocument();
    expect(screen.getByText("Team Agent")).toBeInTheDocument();
    expect(screen.queryByText("Outsider Agent")).not.toBeInTheDocument();
    // The team lens draws the org chart instead of the flat agent list.
    expect(screen.getByTestId("team-tree")).toBeInTheDocument();
    expect(
      screen.getAllByRole("button", { name: "Command" })[0],
    ).toHaveAttribute("href", expect.stringContaining("/chat?agent="));
  });

  it("keeps a staffed department in the team tree before it has agents", () => {
    mocks.orgTree = {
      units: [
        { id: "unit-rd", can_manage: true, name: "研发部", parent_id: "", lead_user_id: "user-1", position: 0 },
        { id: "unit-dev3", can_manage: true, name: "开发三组", parent_id: "unit-rd", lead_user_id: "", position: 1 },
      ],
      members: [
        { user_id: "user-1", unit_id: "unit-rd" },
        { user_id: "user-4", unit_id: "unit-dev3" },
      ],
    };
    mocks.agents = [ALPHA];
    mocks.viewState.sortField = "name";
    mocks.viewState.scope = "mine";
    mocks.viewState.scopeTouched = false;

    renderPage();

    const tree = screen.getByTestId("team-tree");
    expect(within(tree).getByText("研发部")).toBeInTheDocument();
    expect(within(tree).getByText("开发三组")).toBeInTheDocument();
  });

  it("lays sibling departments out on the same level", () => {
    mocks.orgTree = {
      units: [
        { id: "unit-rd", can_manage: true, name: "研发部", parent_id: "", lead_user_id: "user-1", position: 0 },
        { id: "unit-dev2", can_manage: true, name: "开发二组", parent_id: "unit-rd", lead_user_id: "", position: 1 },
        { id: "unit-dev3", can_manage: true, name: "开发三组", parent_id: "unit-rd", lead_user_id: "", position: 2 },
      ],
      members: [
        { user_id: "user-1", unit_id: "unit-rd" },
        { user_id: "user-2", unit_id: "unit-dev2" },
        { user_id: "user-4", unit_id: "unit-dev3" },
      ],
    };
    mocks.agents = [ALPHA];
    mocks.viewState.sortField = "name";
    mocks.viewState.scope = "mine";
    mocks.viewState.scopeTouched = false;

    renderPage();

    const siblings = screen.getByTestId("department-children");
    const grid = siblings.querySelector<HTMLElement>(".grid");
    expect(grid).not.toBeNull();
    expect(within(grid!).getByText("开发二组")).toBeInTheDocument();
    expect(within(grid!).getByText("开发三组")).toBeInTheDocument();
  });

  it("honours the lead's own scope choice over the team default", () => {
    renderAsLead();
    mocks.viewState.scopeTouched = true;

    renderPage();

    expect(
      screen.getByRole("heading", { name: "My agents", level: 1 }),
    ).toBeInTheDocument();
    expect(screen.getByText("Alpha Agent")).toBeInTheDocument();
    expect(screen.queryByText("Team Agent")).not.toBeInTheDocument();
  });

  it("shows a project's team as its people, agents or not", () => {
    renderAsLead();
    mocks.isProject = true;
    mocks.agents = [ALPHA, TEAMMATE_AGENT];
    mocks.members = [
      { user_id: "user-1", role: "owner", name: "Ada", email: "ada@example.com" },
      { user_id: "user-2", role: "member", name: "Bo", email: "bo@example.com" },
      { user_id: "user-3", role: "member", name: "Cy", email: "cy@example.com" },
    ];
    mocks.viewState.scopeTouched = false;

    renderPage();

    expect(
      screen.getByRole("heading", { name: "Team agents", level: 1 }),
    ).toBeInTheDocument();
    const roster = screen.getByTestId("project-team-roster");
    // The tree starts at the project, led by its owners, then fans out to people.
    expect(within(roster).getByText("AIHUB")).toBeInTheDocument();
    expect(within(roster).getByText("3 members")).toBeInTheDocument();
    expect(within(roster).getAllByText("Ada")).toHaveLength(2);
    expect(within(roster).getByText("Bo")).toBeInTheDocument();
    expect(within(roster).getByText("Cy")).toBeInTheDocument();
    // Members without a projected agent stay on the roster.
    expect(within(roster).getByText("No agent yet")).toBeInTheDocument();
    expect(within(roster).getByText("Alpha Agent")).toBeInTheDocument();
    expect(within(roster).getByText("Team Agent")).toBeInTheDocument();
    expect(screen.queryByTestId("team-tree")).not.toBeInTheDocument();
  });

  it("shows the department roster in a project's team, marking colleagues outside it", () => {
    renderAsLead();
    mocks.isProject = true;
    mocks.members = [
      { user_id: "user-1", role: "owner", name: "Ada", email: "ada@example.com" },
    ];
    mocks.orgTree.members = [
      { user_id: "user-1", unit_id: "dept-1", name: "Ada", email: "ada@example.com", in_project: true },
      { user_id: "user-9", unit_id: "dept-1", name: "Dan", email: "dan@example.com", in_project: false },
    ];
    mocks.viewState.scopeTouched = false;

    renderPage();

    const roster = screen.getByTestId("project-team-roster");
    expect(within(roster).getByText("Dan")).toBeInTheDocument();
    expect(within(roster).getByText("Not in project")).toBeInTheDocument();
  });

  it("drops a selection made elsewhere when the project roster opens", async () => {
    renderAsLead();
    mocks.isProject = true;
    mocks.members = [
      { user_id: "user-1", role: "owner", name: "Ada", email: "ada@example.com" },
      { user_id: "user-2", role: "member", name: "Bo", email: "bo@example.com" },
    ];
    mocks.viewState.scope = "all";
    const adapter = makeAdapter();
    const page = () => (
      <NavigationProvider value={adapter}>
        <AgentsPage />
      </NavigationProvider>
    );
    const { rerender } = renderWithI18n(page());

    fireEvent.click(screen.getAllByRole("checkbox", { name: "Select row" })[0]!);
    expect(screen.getByRole("toolbar", { name: "1 selected" })).toBeInTheDocument();

    mocks.viewState.scope = "team";
    rerender(page());

    expect(screen.getByTestId("project-team-roster")).toBeInTheDocument();
    await waitFor(() => {
      expect(screen.queryByRole("toolbar", { name: "1 selected" })).not.toBeInTheDocument();
    });
  });

  it("searches a project's roster by name or email", () => {
    renderAsLead();
    mocks.isProject = true;
    mocks.members = [
      { user_id: "user-1", role: "owner", name: "Ada", email: "ada@example.com" },
      { user_id: "user-2", role: "member", name: "Bo", email: "bo@corp.test" },
    ];
    mocks.viewState.scopeTouched = false;
    mocks.viewState.search = "corp";

    renderPage();

    // Ada still leads the project card; only her member card is filtered out.
    expect(screen.getByRole("link", { name: "Bo" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Ada" })).not.toBeInTheDocument();
  });

  it("keeps a plain member on their own agents", () => {
    renderAsLead();
    mocks.viewState.scopeTouched = false;
    mocks.orgTree = {
      units: [{ id: "unit-a", can_manage: false }],
      members: [
        { user_id: "user-1", unit_id: "unit-a" },
        { user_id: "user-2", unit_id: "unit-a" },
      ],
    };

    renderPage();

    expect(
      screen.getByRole("heading", { name: "My agents", level: 1 }),
    ).toBeInTheDocument();
    expect(screen.queryByText("Team Agent")).not.toBeInTheDocument();
    expect(screen.queryByText("Outsider Agent")).not.toBeInTheDocument();
  });
});
