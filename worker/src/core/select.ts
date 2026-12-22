import { type Contest, PLATFORM, contestLink, utcMs } from "./format.ts";

export interface Rules {
  include: Record<string, string[]>;
  exclude?: Record<string, string[]>;
  maxDurationHours: number;
  mergeCodeforcesDivs: boolean;
  leadMinutes: number;
  minLeadMinutes: number;
}

export interface ReminderWindow {
  opensMs: number;
  closesMs: number;
}

export interface SelectedContest extends Contest {
  twinKeys?: string[];
}

const MIN_MS = 60_000;
const DIV = /Div\.\s*([1-4])\b/;
const COMBINED_DIV = /Div\.\s*\d\s*\+|\+\s*Div\./;

function divOf(c: Contest): number | undefined {
  if (c.resource_id !== 1 || COMBINED_DIV.test(c.event)) return undefined;
  const div = c.event.match(DIV)?.[1];
  return div === undefined ? undefined : Number(div);
}

function matchesRules(c: Contest, rules: Rules): boolean {
  const platform = PLATFORM[c.resource_id];
  if (!platform || c.duration > rules.maxDurationHours * 3600) return false;
  const matches = (patterns: string[] | undefined) => (patterns ?? []).some((p) => new RegExp(p, "i").test(c.event));
  return matches(rules.include[platform]) && !matches(rules.exclude?.[platform]);
}

function mergeCodeforcesDivs(contests: Contest[]): SelectedContest[] {
  return contests.flatMap((c) => {
    if (divOf(c) === undefined) return [c];
    const group = contests.filter((o) => o.start === c.start && divOf(o) !== undefined);
    const divs = [...new Set(group.map(divOf))].sort();
    if (divs.length < 2) return [c];
    const top = group.find((o) => divOf(o) === divs.at(-1));
    if (c !== top) return [];
    const name = divs.map((div) => `Div. ${div}`).join(" + ");
    return [{ ...c, event: c.event.replace(DIV, name), twinKeys: group.filter((o) => o !== c).map(reminderKey) }];
  });
}

export function selectContests(list: readonly Contest[], rules: Rules): SelectedContest[] {
  const kept = list.filter((c) => matchesRules(c, rules));
  return rules.mergeCodeforcesDivs ? mergeCodeforcesDivs(kept) : kept;
}

export const reminderKey = (c: Contest): string => `${c.resource_id}|${contestLink(c) ?? c.href}`;

export function reminderWindow(c: Contest, rules: Rules): ReminderWindow {
  const startMs = utcMs(c.start);
  return { opensMs: startMs - rules.leadMinutes * MIN_MS, closesMs: startMs - rules.minLeadMinutes * MIN_MS };
}

export function dueReminders(list: readonly Contest[], rules: Rules, nowMs: number): SelectedContest[] {
  return selectContests(list, rules).filter((c) => {
    const { opensMs, closesMs } = reminderWindow(c, rules);
    return opensMs <= nowMs && nowMs <= closesMs;
  });
}

export function missedReminders(
  list: readonly Contest[],
  rules: Rules,
  nowMs: number,
  lastTickMs: number,
): SelectedContest[] {
  return selectContests(list, rules).filter((c) => {
    const { opensMs, closesMs } = reminderWindow(c, rules);
    return lastTickMs < opensMs && closesMs < nowMs;
  });
}

export function unlinkedContests(list: readonly Contest[], rules: Rules, nowMs: number): Contest[] {
  return selectContests(list, rules).filter(
    (c) => nowMs <= reminderWindow(c, rules).closesMs && contestLink(c) === undefined,
  );
}
