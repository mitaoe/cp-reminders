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
  div1Key?: string;
}

const MIN_MS = 60_000;
const PURE_DIV = { 1: /Div\.\s*1(?!\s*\+)\b/, 2: /Div\.\s*2\b/ } as const;
const COMBINED_DIV = /Div\.\s*1\s*\+/;

function isPureDiv(c: Contest, div: 1 | 2): boolean {
  return c.resource_id === 1 && PURE_DIV[div].test(c.event) && !COMBINED_DIV.test(c.event);
}

function matchesRules(c: Contest, rules: Rules): boolean {
  const platform = PLATFORM[c.resource_id];
  if (!platform || c.duration > rules.maxDurationHours * 3600) return false;
  const matches = (patterns: string[] | undefined) => (patterns ?? []).some((p) => new RegExp(p, "i").test(c.event));
  return matches(rules.include[platform]) && !matches(rules.exclude?.[platform]);
}

function mergeCodeforcesDivs(contests: Contest[]): SelectedContest[] {
  const twin = (c: Contest, div: 1 | 2) => contests.find((o) => o !== c && o.start === c.start && isPureDiv(o, div));
  return contests.flatMap((c) => {
    if (isPureDiv(c, 1) && twin(c, 2)) return [];
    const div1 = isPureDiv(c, 2) ? twin(c, 1) : undefined;
    if (div1) return [{ ...c, event: c.event.replace(PURE_DIV[2], "Div. 1 + Div. 2"), div1Key: reminderKey(div1) }];
    return [c];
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
