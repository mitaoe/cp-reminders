import { type Contest, type Tip, type TipOverrides, contestLink, contestName, formatReminder, isoUtc, utcMs } from "./core/format.ts";
import { type SelectedContest, dueReminders, missedReminders, reminderKey, reminderWindow } from "./core/select.ts";
import { rules, tipRules } from "./config.ts";
import { ensureSnapshot } from "./contests.ts";
import type { Fetcher } from "./env.ts";
import { MISSED_WINDOW, NO_CONTEST_LINK } from "./errors.ts";
import { storeCountsStatement } from "./health.ts";
import { getMeta, setMeta } from "./meta.ts";
import { sweepStatements } from "./reminders.ts";
import { loadOverrides } from "./tips.ts";
import { maybeWake } from "./wake.ts";

export interface TickResult {
  fetched: boolean;
  queued: number;
  woke: boolean;
  errors: string[];
}

export type Row =
  | { key: string; status: "queued"; text: string; nameReplaced: boolean }
  | { key: string; status: "failed"; text: ""; lastError: typeof NO_CONTEST_LINK }
  | { key: string; status: "expired"; text: ""; lastError: typeof MISSED_WINDOW };

export function dueRow(c: Contest, tips: readonly Tip[], overrides: TipOverrides): Row {
  const key = reminderKey(c);
  if (contestLink(c) === undefined) return { key, status: "failed", text: "", lastError: NO_CONTEST_LINK };
  return { key, status: "queued", text: formatReminder(c, tips, overrides), nameReplaced: contestName(c).replaced };
}

export function missedRow(c: Contest): Row {
  return { key: reminderKey(c), status: "expired", text: "", lastError: MISSED_WINDOW };
}

export function insertStatement(db: D1Database, c: SelectedContest, row: Row, nowMs: number): D1PreparedStatement {
  return db
    .prepare(
      "INSERT INTO reminders (key, resource_id, href, start_utc, deadline_utc, text, status, last_error, created_at, updated_at) " +
        "SELECT ?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?9 " +
        "WHERE NOT EXISTS (SELECT 1 FROM reminders WHERE key IN (SELECT value FROM json_each(?10))) " +
        "AND NOT EXISTS (SELECT 1 FROM reminder_twins WHERE twin_key IN (SELECT ?1 UNION ALL SELECT value FROM json_each(?10))) " +
        "ON CONFLICT(key) DO NOTHING",
    )
    .bind(
      row.key,
      c.resource_id,
      c.href,
      isoUtc(utcMs(c.start)),
      isoUtc(reminderWindow(c, rules).closesMs),
      row.text,
      row.status,
      row.status === "queued" ? null : row.lastError,
      isoUtc(nowMs),
      JSON.stringify(c.twinKeys ?? []),
    );
}

export function twinsStatement(db: D1Database, c: SelectedContest, nowMs: number): D1PreparedStatement {
  return db
    .prepare(
      "INSERT INTO reminder_twins (twin_key, reminder_key) SELECT value, ?1 FROM json_each(?2) " +
        "WHERE EXISTS (SELECT 1 FROM reminders WHERE key = ?1 AND created_at = ?3) " +
        "ON CONFLICT(twin_key) DO NOTHING",
    )
    .bind(reminderKey(c), JSON.stringify(c.twinKeys ?? []), isoUtc(nowMs));
}

function reportInserted(row: Row, errors: string[]): void {
  if (row.status === "queued") {
    if (row.nameReplaced) console.error(`contest name replaced by the fallback name: ${row.key}`);
    return;
  }
  const error = row.status === "failed" ? `no contest link: ${row.key}` : `missed reminder window: ${row.key}`;
  console.error(error);
  errors.push(error);
}

export async function runTick(env: Env, nowMs: number, fetcher: Fetcher): Promise<TickResult> {
  const errors: string[] = [];
  const lastTickAt = await getMeta(env.DB, "last_tick_at");
  const snapshot = await ensureSnapshot(env, nowMs, fetcher);
  if (snapshot.error) errors.push(`contest fetch: ${snapshot.error}`);

  const due = dueReminders(snapshot.contests, rules, nowMs);
  const overrides = due.length > 0 ? await loadOverrides(env) : {};
  const missed = lastTickAt === null ? [] : missedReminders(snapshot.contests, rules, nowMs, Date.parse(lastTickAt));
  const entries = [
    ...due.map((c) => ({ c, row: dueRow(c, tipRules, overrides) })),
    ...missed.map((c) => ({ c, row: missedRow(c) })),
  ];

  const sweeps = sweepStatements(env.DB, nowMs);
  const inserts = entries.map(({ c, row }) => insertStatement(env.DB, c, row, nowMs));
  const twins = entries.filter(({ c }) => c.twinKeys).map(({ c }) => twinsStatement(env.DB, c, nowMs));
  const outcomes = await env.DB.batch([
    ...sweeps,
    ...inserts,
    ...twins,
    storeCountsStatement(env.DB, nowMs),
    setMeta(env.DB, "last_tick_at", isoUtc(nowMs)),
  ]);
  const inserted = entries.filter((_, i) => outcomes[sweeps.length + i]!.meta.changes > 0).map(({ row }) => row);
  for (const row of inserted) reportInserted(row, errors);
  const queued = inserted.filter((row) => row.status === "queued").length;

  const wake = await maybeWake(env, nowMs, fetcher);
  if (wake.error) errors.push(wake.error);
  return { fetched: snapshot.fetched, queued, woke: wake.woke, errors };
}
