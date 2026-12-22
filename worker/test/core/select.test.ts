import { describe, expect, test } from "vitest";
import { type Contest, contestName, utcMs } from "../../src/core/format.ts";
import {
  type Rules,
  dueReminders,
  missedReminders,
  reminderKey,
  reminderWindow,
  selectContests,
  unlinkedContests,
} from "../../src/core/select.ts";

const MIN = 60_000;

const RULES: Rules = {
  include: { Codechef: ["^Starters"], Codeforces: ["Codeforces Round"] },
  maxDurationHours: 5,
  mergeCodeforcesDivs: true,
  leadMinutes: 60,
  minLeadMinutes: 15,
};

const contest: Contest = {
  resource_id: 2,
  event: "Starters 264",
  start: "2026-11-11T14:30:00",
  duration: 7200,
  href: "https://www.codechef.com/START264",
};
const start = utcMs(contest.start);
const opens = start - RULES.leadMinutes * MIN;
const closes = start - RULES.minLeadMinutes * MIN;

describe("reminderWindow", () => {
  test("opens leadMinutes and closes minLeadMinutes before the start", () => {
    expect(reminderWindow(contest, RULES)).toEqual({ opensMs: opens, closesMs: closes });
  });
});

describe("dueReminders", () => {
  test("includes a contest from the moment its window opens until it closes", () => {
    expect(dueReminders([contest], RULES, opens - 1000)).toHaveLength(0);
    expect(dueReminders([contest], RULES, opens)).toHaveLength(1);
    expect(dueReminders([contest], RULES, closes)).toHaveLength(1);
    expect(dueReminders([contest], RULES, closes + 1000)).toHaveLength(0);
  });
});

describe("missedReminders", () => {
  test("includes a contest whose window lies entirely between the previous tick and now", () => {
    expect(missedReminders([contest], RULES, closes, opens - 1000)).toHaveLength(0);
    expect(missedReminders([contest], RULES, closes + 1000, opens - 1000)).toHaveLength(1);
    expect(missedReminders([contest], RULES, start + 10 * 60 * MIN, opens - 1000)).toHaveLength(1);
  });

  test("excludes a contest whose window was open at the previous tick", () => {
    expect(missedReminders([contest], RULES, closes + 1000, opens)).toHaveLength(0);
    expect(missedReminders([contest], RULES, closes + 1000, closes)).toHaveLength(0);
    expect(missedReminders([contest], RULES, closes + 1000, opens + 1000)).toHaveLength(0);
  });

  test("leaves every window that closes between two ticks to exactly one of them", () => {
    const times = [opens - 1000, opens, opens + 1000, closes - 1000, closes, closes + 1000];
    for (const sinceMs of times) {
      for (const nowMs of times.filter((t) => t > sinceMs)) {
        const dueBefore = dueReminders([contest], RULES, sinceMs).length;
        const dueNow = dueReminders([contest], RULES, nowMs).length;
        const missed = missedReminders([contest], RULES, nowMs, sinceMs).length;
        expect(missed * (dueBefore + dueNow)).toBe(0);
        if (sinceMs <= closes && closes < nowMs) expect(dueBefore + missed).toBe(1);
      }
    }
  });

  test("considers only selected contests", () => {
    const other = { ...contest, event: "Monday Munch 12", href: "https://www.codechef.com/MM12" };
    expect(missedReminders([other], RULES, closes + 1000, opens - 1000)).toHaveLength(0);
  });
});

describe("selectContests: Codeforces rounds of pure divisions that start together", () => {
  const round = (name: string, id: number, start = "2026-11-11T14:35:00"): Contest => ({
    resource_id: 1,
    event: name,
    start,
    duration: 7200,
    href: `https://codeforces.com/contests/${id}`,
  });
  const div = (n: number) => round(`Codeforces Round 1142 (Div. ${n})`, 2300 + n);

  test("merges three divisions into one reminder named with every division, under the highest division", () => {
    const selected = selectContests([div(1), div(2), div(3)], RULES);
    expect(selected).toEqual([
      { ...div(3), event: "Codeforces Round 1142 (Div. 1 + Div. 2 + Div. 3)", twinKeys: [reminderKey(div(1)), reminderKey(div(2))] },
    ]);
    expect(selected[0]!.href).toBe("https://codeforces.com/contests/2303");
  });

  test("merges Div. 1 and Div. 2 under Div. 2", () => {
    expect(selectContests([div(1), div(2)], RULES)).toEqual([
      { ...div(2), event: "Codeforces Round 1142 (Div. 1 + Div. 2)", twinKeys: [reminderKey(div(1))] },
    ]);
  });

  test("merges Div. 3 and Div. 4 under Div. 4", () => {
    expect(selectContests([div(3), div(4)], RULES)).toEqual([
      { ...div(4), event: "Codeforces Round 1142 (Div. 3 + Div. 4)", twinKeys: [reminderKey(div(3))] },
    ]);
  });

  test("merges Div. 1 and Div. 3 under Div. 3", () => {
    expect(selectContests([div(1), div(3)], RULES)).toEqual([
      { ...div(3), event: "Codeforces Round 1142 (Div. 1 + Div. 3)", twinKeys: [reminderKey(div(1))] },
    ]);
  });

  test("merges all four divisions under Div. 4, whatever order they are listed in", () => {
    const twinKeys = [1, 2, 3].map((n) => reminderKey(div(n)));
    for (const listed of [[1, 2, 3, 4], [4, 2, 1, 3]]) {
      const selected = selectContests(listed.map(div), RULES);
      expect(selected).toHaveLength(1);
      expect(selected[0]).toMatchObject({ ...div(4), event: "Codeforces Round 1142 (Div. 1 + Div. 2 + Div. 3 + Div. 4)" });
      expect([...selected[0]!.twinKeys!].sort()).toEqual(twinKeys);
    }
  });

  test("keeps a round that Codeforces named as combined, and a pure round that starts with it", () => {
    const combined = round("Codeforces Round 1142 (Div. 1 + Div. 2)", 2302);
    const pure = div(3);
    const selected = selectContests([combined, pure], RULES);
    expect(selected).toEqual([combined, pure]);
    expect(selected.every((c) => !("twinKeys" in c))).toBe(true);
  });

  test("keeps rounds that start at different times apart", () => {
    const later = round("Codeforces Round 1143 (Div. 2)", 2400, "2026-11-12T14:35:00");
    expect(selectContests([div(1), later], RULES)).toEqual([div(1), later]);
  });

  test("keeps two rounds of the same division apart", () => {
    const other = round("Codeforces Round 1143 (Div. 3)", 2400);
    const selected = selectContests([div(3), other], RULES);
    expect(selected).toEqual([div(3), other]);
    expect(selected.every((c) => !("twinKeys" in c))).toBe(true);
  });

  test("keeps a lone pure round as it is, without twin keys", () => {
    const [selected] = selectContests([div(3)], RULES);
    expect(selected).toEqual(div(3));
    expect(selected).not.toHaveProperty("twinKeys");
  });

  test("keeps the divisions apart when merging is off", () => {
    expect(selectContests([div(1), div(2)], { ...RULES, mergeCodeforcesDivs: false })).toEqual([div(1), div(2)]);
  });

  test("names a sponsored round with every division", () => {
    const sponsored = (n: number) => round(`Sponsor Round (Codeforces Round 1142, Div. ${n})`, 2300 + n);
    const [selected] = selectContests([sponsored(1), sponsored(2), sponsored(3)], RULES);
    expect(contestName(selected!).text).toBe("Codeforces Round 1142 (Div. 1 + Div. 2 + Div. 3)");
  });
});

describe("unlinkedContests", () => {
  const unlinked = { ...contest, resource_id: 1, event: "Codeforces Round 1 (Div. 3)", href: "https://codeforces.com/blog/entry/1" };

  test("counts selected contests without a contest link until their window closes", () => {
    expect(unlinkedContests([unlinked, contest], RULES, closes)).toEqual([unlinked]);
    expect(unlinkedContests([unlinked], RULES, closes + 1000)).toHaveLength(0);
  });
});
