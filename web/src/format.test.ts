import { expect, test } from "vitest";
import type { Job, RecordingItem } from "./api";
import { applyJob, audioDeleted, clock, day, length, noteBody, obsidianLink } from "./format";

const rec = (id: string, job: Job | null = null): RecordingItem =>
  ({ id, name: id, durationMs: 1, recordedAt: "2026-01-01T00:00:00Z", untitled: false, job });
const job = (id: string, createdAt: string, recs: string[]) =>
  ({ id, createdAt, recordings: recs.map((r) => rec(r)) }) as unknown as Job;

test("day labels", () => {
  const now = new Date(2026, 11, 31, 0, 5);
  expect(day(new Date(2026, 11, 31, 0, 1).toISOString(), now)).toBe("Today");
  expect(day(new Date(2026, 11, 30, 23, 59).toISOString(), now)).toBe("Yesterday");
  expect(day(new Date(2025, 11, 28).toISOString(), now)).toContain("2025");
});

test("lengths and clocks", () => {
  expect([20_000, 48 * 60_000, 3_600_000, 72 * 60_000].map(length)).toEqual(["< 1 min", "48 min", "1 hr", "1 hr 12 min"]);
  expect([221_000, 3_725_000, -5].map(clock)).toEqual(["3:41", "1:02:05", "0:00"]);
});

test("a late update for an older job doesn't replace a newer one", () => {
  const newer = job("new", "2026-01-02T00:00:00Z", ["a"]);
  const rows = [rec("a", newer), rec("b"), rec("c")];
  const out = applyJob(rows, job("old", "2026-01-01T00:00:00Z", ["a", "b"]));
  expect(out.map((r) => r.job?.id)).toEqual(["new", "old", undefined]);
});

test("a slow reply doesn't undo a later live update", () => {
  const at = (rev: number) => ({ ...job("j", "2026-01-01T00:00:00Z", ["a"]), rev });
  expect(applyJob([rec("a", at(3))], at(2))[0].job?.rev).toBe(3);
  expect(applyJob([rec("a", at(3))], at(4))[0].job?.rev).toBe(4);
});

test("deleted audio is per recording", () => {
  const j = { ...job("j", "2026-01-01T00:00:00Z", ["a", "b"]), audioDeleted: ["a"] };
  expect([audioDeleted(j, "a"), audioDeleted(j, "b"), audioDeleted(null, "a")]).toEqual([true, false, false]);
});

test("note helpers", () => {
  expect(noteBody("---\ntags: [x]\n---\n\n# Hi\n---\n", "Hi")).toBe("---\n");
  expect(noteBody("# Other\ntext", "Hi")).toBe("# Other\ntext");
  expect(noteBody("See [[Plan]] and [[a/b|the list]].", "Hi")).toBe("See Plan and the list.");
  expect(obsidianLink({ vaultName: "my vault", notePath: "Work/A & B.md" } as Job)).toBe(
    "obsidian://open?vault=my%20vault&file=Work%2FA%20%26%20B",
  );
});
