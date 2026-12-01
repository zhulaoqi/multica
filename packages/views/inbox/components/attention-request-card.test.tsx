import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { InboxItem } from "@multica/core/types";
import en from "../../locales/en/inbox.json";

// The card reads the live request through `useQuery`, so the stub is a mutable
// response each test sets before rendering — that is exactly the contract the
// card relies on (details are only a creation-time fallback).
const h = vi.hoisted(() => ({
  live: null as Record<string, unknown> | null,
  mutate: vi.fn(),
  pending: false,
  toastSuccess: vi.fn(),
  toastError: vi.fn(),
}));

vi.mock("@tanstack/react-query", () => ({
  useQuery: () => ({ data: h.live }),
}));
vi.mock("@multica/core/inbox/queries", () => ({
  attentionRequestOptions: (id: string) => ({
    queryKey: ["attention", id],
    queryFn: async () => h.live,
  }),
}));
vi.mock("@multica/core/inbox/mutations", () => ({
  useAnswerAttention: () => ({ mutate: h.mutate, isPending: h.pending }),
}));
vi.mock("@multica/core/api", () => ({
  ApiError: class ApiError extends Error {
    status: number;
    constructor(message: string, status: number) {
      super(message);
      this.status = status;
    }
  },
}));
vi.mock("sonner", () => ({
  toast: { success: h.toastSuccess, error: h.toastError },
}));
vi.mock("../../i18n", () => ({
  useT: () => ({
    t: (accessor: (dict: unknown) => string, params?: Record<string, string>) => {
      const template = accessor(en);
      if (!params) return template;
      return template.replace(
        /\{\{(\w+)\}\}/g,
        (_, key: string) => params[key] ?? "",
      );
    },
  }),
}));

import { ApiError } from "@multica/core/api";
import { AttentionRequestCard } from "./attention-request-card";

function item(overrides: Partial<InboxItem> = {}): InboxItem {
  return {
    id: "inbox-1",
    workspace_id: "workspace-1",
    recipient_type: "member",
    recipient_id: "member-1",
    actor_type: "agent",
    actor_id: "agent-1",
    type: "agent_attention",
    severity: "action_required",
    issue_id: null,
    title: "Deploy plan",
    body: "Which environment should I deploy to?",
    issue_status: null,
    read: false,
    archived: false,
    created_at: "2026-12-01T08:00:00Z",
    details: {
      attention_id: "attn-1",
      issue_id: "issue-1",
      question: "Which environment should I deploy to?",
      options: '["staging","production"]',
      agent_name: "Deployer",
      expires_at: "2030-01-01T00:00:00Z",
    },
    ...overrides,
  };
}

function openRequest(overrides: Record<string, unknown> = {}) {
  return {
    id: "attn-1",
    workspace_id: "workspace-1",
    issue_id: "issue-1",
    task_id: "task-1",
    agent_id: "agent-1",
    recipient_id: "member-1",
    question: "Which environment should I deploy to?",
    options: ["staging", "production"],
    status: "open",
    expires_at: "2030-01-01T00:00:00Z",
    created_at: "2026-12-01T08:00:00Z",
    updated_at: "2026-12-01T08:00:00Z",
    ...overrides,
  };
}

beforeEach(() => {
  h.live = openRequest();
  h.mutate.mockReset();
  h.pending = false;
  h.toastSuccess.mockReset();
  h.toastError.mockReset();
});

describe("AttentionRequestCard", () => {
  it("answers with a fixed option", () => {
    render(<AttentionRequestCard item={item()} />);

    expect(screen.getByText("Question from Deployer")).toBeInTheDocument();
    expect(
      screen.getByText("Which environment should I deploy to?"),
    ).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "production" }));

    expect(h.mutate).toHaveBeenCalledOnce();
    const [variables, options] = h.mutate.mock.calls[0]!;
    expect(variables).toEqual({ id: "attn-1", answer: "production" });

    options.onSuccess();
    expect(h.toastSuccess).toHaveBeenCalledWith("Answer sent");
  });

  it("falls back to free text when the request has no options", () => {
    h.live = openRequest({ options: [] });

    render(<AttentionRequestCard item={item({ details: {
      attention_id: "attn-1",
      question: "Which environment should I deploy to?",
      options: "[]",
    } })} />);

    fireEvent.change(screen.getByPlaceholderText("Type your answer…"), {
      target: { value: "  staging please  " },
    });
    fireEvent.click(screen.getByRole("button", { name: "Send answer" }));

    expect(h.mutate).toHaveBeenCalledOnce();
    expect(h.mutate.mock.calls[0]![0]).toEqual({
      id: "attn-1",
      answer: "staging please",
    });
  });

  it("shows the settled answer instead of the answer controls", () => {
    h.live = openRequest({ status: "answered", answer: "staging" });

    render(<AttentionRequestCard item={item()} />);

    expect(screen.getByText("Answer: staging")).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "production" }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Send answer" }),
    ).not.toBeInTheDocument();
  });

  it("treats an open request past its deadline as timed out", () => {
    h.live = openRequest({ expires_at: "2000-01-01T00:00:00Z" });

    render(<AttentionRequestCard item={item()} />);

    expect(
      screen.getByText(/No one answered before the deadline/),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "staging" }),
    ).not.toBeInTheDocument();
  });

  it("reports a settled request as no longer open on a 409", () => {
    h.mutate.mockImplementation((_variables, options) => {
      options.onError(new ApiError("conflict", 409, "Conflict"));
    });

    render(<AttentionRequestCard item={item()} />);
    fireEvent.click(screen.getByRole("button", { name: "staging" }));

    expect(h.toastError).toHaveBeenCalledWith(
      "This request is no longer open",
    );
  });
});
