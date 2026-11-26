import { render } from "preact";
import { expect, it, vi } from "vitest";
import type { HandoffView, Status } from "../src/api";
import { LastMile } from "../src/pages/lastmile";

vi.stubGlobal("fetch", vi.fn(async () => new Response("{}")));

const view = (hash: string, file: string): HandoffView => ({
  id: "h1", repo: "o/r", branch: "feature/x", worktree: "/wt", base: "main", title: "T", state: "needs-human", reason: "uncommitted changes",
  autonomy: { fix_ci: true, address_reviews: true, merge: "off" }, max_fix_rounds: 3, created: "", updated: "2026-11-12T10:00:00Z",
  pr_number: 7, over: false, reviewing: [], depth: 0, dirty_hash: hash,
  dirty: { status: hash, message: "Suggested", files: [{ path: file, code: "M", add: 1, del: 0 }] },
});
const status = (v: HandoffView) => ({ handoffs: [v], needs_human: [v] }) as unknown as Status;

// A new worktree status is a new panel: a draft for the old files must not be committed against the new ones.
it("starts the dirty panel over when the worktree changes", () => {
  const el = document.createElement("div");
  render(<LastMile status={status(view("A", "a.go"))} id="h1" />, el);
  const msg = el.querySelector<HTMLTextAreaElement>("#dirty-msg")!;
  msg.value = "my draft for A";
  msg.dispatchEvent(new Event("input", { bubbles: true }));
  el.querySelector<HTMLInputElement>('input[aria-label="Commit a.go"]')!.click();

  render(<LastMile status={status(view("B", "b.go"))} id="h1" />, el);
  expect(el.querySelector<HTMLTextAreaElement>("#dirty-msg")!.value).toBe("Suggested");
  expect(el.querySelector<HTMLInputElement>('input[aria-label="Commit b.go"]')!.checked).toBe(true);
});

it("resumes with the instructions typed for the next agent run", async () => {
  const el = document.createElement("div");
  const v = { ...view("", ""), dirty: undefined, dirty_hash: undefined, reason: "rebase conflict: x.py (a protected path is in conflict)" };
  render(<LastMile status={status(v)} id="h1" />, el);
  const send = [...el.querySelectorAll("button")].find((b) => b.textContent === "Resume with instructions")!;
  expect(send.disabled).toBe(true);
  const box = el.querySelector<HTMLTextAreaElement>("#resume-instructions")!;
  box.value = "keep both migrations";
  box.dispatchEvent(new Event("input", { bubbles: true }));
  await new Promise((r) => setTimeout(r));
  expect(send.disabled).toBe(false);
  send.click();
  await vi.waitFor(() => expect(vi.mocked(fetch).mock.calls.some(([u]) => String(u).endsWith("/resume"))).toBe(true));
  const fetchMock = vi.mocked(fetch);
  const [url, init] = fetchMock.mock.calls.find(([u]) => String(u).endsWith("/resume"))!;
  expect(String(url)).toContain("/api/handoffs/h1/resume");
  expect(init?.body).toBe(JSON.stringify({ instructions: "keep both migrations" }));
});
