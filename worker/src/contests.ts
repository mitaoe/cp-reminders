import { type Contest, PLATFORM, isoUtc, utcMs } from "./core/format.ts";
import { unlinkedContests } from "./core/select.ts";
import { rules } from "./config.ts";
import type { Fetcher } from "./env.ts";
import { FAILURE, UpstreamError, errorMessage, failureCode, httpFailure } from "./errors.ts";
import { deleteMeta, setMeta } from "./meta.ts";

export type Source = "clist" | "codeforces";

export interface SnapshotResult {
  contests: Contest[];
  fetched: boolean;
  error?: string;
}

export const SNAPSHOT_TTL_MS = 60 * 60_000;
export const SNAPSHOT_LOOKBACK_MS = 24 * 60 * 60_000;
const REQUEST_TIMEOUT_MS = 8_000;

const isoNoZ = (ms: number) => isoUtc(ms).slice(0, 19);
const byStart = (a: Contest, b: Contest) => a.start.localeCompare(b.start);
const inLookback = (startMs: number, nowMs: number) => startMs > nowMs - SNAPSHOT_LOOKBACK_MS;

interface CodeforcesContest {
  id: number;
  name: string;
  phase: string;
  durationSeconds: number;
  startTimeSeconds?: number;
}

interface CodeforcesResponse {
  status: string;
  comment?: string;
  result?: CodeforcesContest[];
}

const fieldsOf = (record: unknown) => (record ?? {}) as Record<string, unknown>;

function startParses(start: string): boolean {
  try {
    utcMs(start);
    return true;
  } catch {
    return false;
  }
}

function isClistContest(record: unknown): record is Contest {
  const { resource_id, event, start, duration, href } = fieldsOf(record);
  return (
    Number.isFinite(resource_id) &&
    typeof event === "string" &&
    typeof start === "string" &&
    startParses(start) &&
    Number.isFinite(duration) &&
    typeof href === "string"
  );
}

function isCodeforcesContest(record: unknown): record is CodeforcesContest {
  const { id, name, durationSeconds, startTimeSeconds } = fieldsOf(record);
  return (
    Number.isFinite(id) &&
    typeof name === "string" &&
    Number.isFinite(durationSeconds) &&
    (startTimeSeconds === undefined ||
      (typeof startTimeSeconds === "number" && !Number.isNaN(new Date(startTimeSeconds * 1000).getTime())))
  );
}

function dropMalformed<T>(source: Source, records: unknown[], isValid: (record: unknown) => record is T): T[] {
  const valid = records.filter(isValid);
  const dropped = records.length - valid.length;
  if (dropped > 0) console.error(`${source}: dropped ${dropped} malformed contest record(s)`);
  return valid;
}

async function fetchClist(env: Env, nowMs: number, fetcher: Fetcher): Promise<Contest[]> {
  const ids = Object.keys(PLATFORM).join(",");
  const url =
    `https://clist.by/api/v4/contest/?resource_id__in=${ids}` +
    `&start__gt=${isoNoZ(nowMs - SNAPSHOT_LOOKBACK_MS)}&order_by=start&limit=100`;
  const res = await fetcher(url, {
    headers: { Authorization: `ApiKey ${env.CLIST_USERNAME}:${env.CLIST_API_KEY}` },
    signal: AbortSignal.timeout(REQUEST_TIMEOUT_MS),
  });
  if (!res.ok) throw new UpstreamError(httpFailure(res.status), `clist HTTP ${res.status}`);
  const body = (await res.json()) as { objects?: unknown } | null;
  if (!Array.isArray(body?.objects)) throw new UpstreamError(FAILURE.invalid, "clist returned no contest list");
  const contests = dropMalformed("clist", body.objects, isClistContest).map(
    ({ resource_id, event, start, duration, href }) => ({ resource_id, event, start, duration, href }),
  );
  if (contests.length === 0) throw new UpstreamError(FAILURE.empty, "clist returned no contests");
  return contests;
}

async function fetchCodeforces(nowMs: number, fetcher: Fetcher): Promise<Contest[]> {
  const res = await fetcher("https://codeforces.com/api/contest.list?gym=false", {
    signal: AbortSignal.timeout(REQUEST_TIMEOUT_MS),
  });
  if (!res.ok) throw new UpstreamError(httpFailure(res.status), `codeforces HTTP ${res.status}`);
  const body = (await res.json()) as CodeforcesResponse | null;
  if (body?.status !== "OK" || !Array.isArray(body.result)) {
    throw new UpstreamError(FAILURE.invalid, `codeforces: ${body?.comment ?? body?.status ?? "no contest list"}`);
  }
  const contests: Contest[] = [];
  for (const c of dropMalformed("codeforces", body.result, isCodeforcesContest)) {
    if (c.startTimeSeconds === undefined || !inLookback(c.startTimeSeconds * 1000, nowMs)) continue;
    contests.push({
      resource_id: 1,
      event: c.name,
      start: isoNoZ(c.startTimeSeconds * 1000),
      duration: c.durationSeconds,
      href: `https://codeforces.com/contests/${c.id}`,
    });
  }
  if (contests.length === 0) throw new UpstreamError(FAILURE.empty, "codeforces returned no contests");
  return contests.sort(byStart);
}

interface SnapshotRow {
  fetched_at: string;
  payload: string;
}

async function saveSnapshot(
  env: Env,
  nowMs: number,
  source: Source,
  contests: Contest[],
  error: string | null,
): Promise<void> {
  const fetchedAt = isoUtc(nowMs);
  const unlinked = unlinkedContests(contests, rules, nowMs).length;
  if (unlinked > 0) console.error(`${unlinked} upcoming contest(s) without a contest link`);
  await env.DB.batch([
    env.DB
      .prepare(
        "INSERT INTO contest_snapshot (id, source, fetched_at, payload) VALUES (1, ?1, ?2, ?3) " +
          "ON CONFLICT(id) DO UPDATE SET source = excluded.source, fetched_at = excluded.fetched_at, payload = excluded.payload",
      )
      .bind(source, fetchedAt, JSON.stringify(contests)),
    setMeta(env.DB, "last_fetch_at", fetchedAt),
    setMeta(env.DB, "last_fetch_source", source),
    error === null ? deleteMeta(env.DB, "last_fetch_error") : setMeta(env.DB, "last_fetch_error", error),
    unlinked === 0 ? deleteMeta(env.DB, "unlinked_contests") : setMeta(env.DB, "unlinked_contests", String(unlinked)),
  ]);
}

export async function ensureSnapshot(env: Env, nowMs: number, fetcher: Fetcher): Promise<SnapshotResult> {
  const row = await env.DB.prepare("SELECT fetched_at, payload FROM contest_snapshot WHERE id = 1").first<SnapshotRow>();
  const previous: Contest[] = row ? (JSON.parse(row.payload) as Contest[]) : [];
  if (row && nowMs - Date.parse(row.fetched_at) < SNAPSHOT_TTL_MS) return { contests: previous, fetched: false };

  const clist = await attempt("clist", () => fetchClist(env, nowMs, fetcher));
  if ("contests" in clist) {
    await saveSnapshot(env, nowMs, "clist", clist.contests, null);
    return { contests: clist.contests, fetched: true };
  }

  const codeforces = await attempt("codeforces", () => fetchCodeforces(nowMs, fetcher));
  if ("contests" in codeforces) {
    const others = previous.filter((c) => c.resource_id !== 1 && inLookback(utcMs(c.start), nowMs));
    const contests = [...codeforces.contests, ...others].sort(byStart);
    await saveSnapshot(env, nowMs, "codeforces", contests, clist.failure.code);
    return { contests, fetched: true, error: clist.failure.detail };
  }

  await setMeta(env.DB, "last_fetch_error", `${clist.failure.code}; ${codeforces.failure.code}`).run();
  return { contests: previous, fetched: false, error: `${clist.failure.detail}; ${codeforces.failure.detail}` };
}

interface Failure {
  code: string;
  detail: string;
}

type Attempt = { contests: Contest[] } | { failure: Failure };

async function attempt(source: Source, fetch: () => Promise<Contest[]>): Promise<Attempt> {
  try {
    return { contests: await fetch() };
  } catch (e) {
    const detail = errorMessage(e);
    console.error(`${source} fetch failed: ${detail}`);
    return { failure: { code: `${source}: ${failureCode(e)}`, detail } };
  }
}
