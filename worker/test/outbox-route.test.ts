import { env, exports } from "cloudflare:workers";
import { beforeEach, describe, expect, it } from "vitest";
import { getMeta, setMeta } from "../src/meta.ts";
import { MAX_ACK_RESULTS, MAX_CLAIM_ID_LENGTH, MAX_STATE_SESSION_LENGTH } from "../src/outbox.ts";
import { MAX_ATTEMPTS } from "../src/reminders.ts";
import { MIN, NOW, getReminder, resetDb, seedReminder } from "./helpers.ts";

beforeEach(resetDb);

const storeState = (session: string, generation: number) =>
  env.DB.batch([
    setMeta(env.DB, "state_session", session),
    setMeta(env.DB, "state_generation", String(generation)),
  ]);

const storedState = async () => ({
  session: await getMeta(env.DB, "state_session"),
  generation: await getMeta(env.DB, "state_generation"),
});

const BAD_STATES: [string, unknown][] = [
  ["a null state", null],
  ["a string state", "run-1"],
  ["an array state", [{ session: "s", generation: 1 }]],
  ["a missing session", { generation: 1 }],
  ["an empty session", { session: "", generation: 1 }],
  ["a non-string session", { session: 7, generation: 1 }],
  ["an oversized session", { session: "x".repeat(MAX_STATE_SESSION_LENGTH + 1), generation: 1 }],
  ["a missing generation", { session: "s" }],
  ["a negative generation", { session: "s", generation: -1 }],
  ["a fractional generation", { session: "s", generation: 1.5 }],
  ["a string generation", { session: "s", generation: "1" }],
  ["an unsafe generation", { session: "s", generation: 2 ** 53 }],
];

const post = (path: string, body: unknown, token: string | null = env.SENDER_TOKEN) =>
  exports.default.fetch(`https://w.test${path}`, {
    method: "POST",
    headers: { "Content-Type": "application/json", ...(token ? { Authorization: `Bearer ${token}` } : {}) },
    body: typeof body === "string" ? body : JSON.stringify(body),
  });

describe.each(["/outbox/claim", "/outbox/ack"])("%s auth", (path) => {
  it("rejects missing, wrong and other-role tokens", async () => {
    await seedReminder({ key: "a" });
    const body = { claimId: "c", results: [] };
    expect((await post(path, body, null)).status).toBe(401);
    expect((await post(path, body, "wrong")).status).toBe(401);
    expect((await post(path, body, env.TICK_TOKEN)).status).toBe(401);
    expect((await post(path, body, env.ADMIN_TOKEN)).status).toBe(401);
    expect((await getReminder("a"))?.status).toBe("queued");
  });

  it("rejects GET with 405", async () => {
    const res = await exports.default.fetch(`https://w.test${path}`, {
      headers: { Authorization: `Bearer ${env.SENDER_TOKEN}` },
    });
    expect(res.status).toBe(405);
  });
});

describe("POST /outbox/claim", () => {
  it("returns claimed items in the documented shape", async () => {
    const fakeNow = Date.now();
    await seedReminder({
      key: "a",
      start_utc: new Date(fakeNow + 70 * 60_000).toISOString(),
      deadline_utc: new Date(fakeNow + 60 * 60_000).toISOString(),
    });
    const res = await post("/outbox/claim", { claimId: "run-1" });
    expect(res.status).toBe(200);
    expect(await res.json()).toEqual({
      items: [
        {
          key: "a",
          text: "text for a",
          startUtc: new Date(fakeNow + 70 * 60_000).toISOString(),
          deadlineUtc: new Date(fakeNow + 60 * 60_000).toISOString(),
        },
      ],
    });
    expect(await getReminder("a")).toMatchObject({ status: "claimed", claim_id: "run-1" });
  });

  it("returns an empty list when the outbox is empty", async () => {
    expect(await (await post("/outbox/claim", { claimId: "run-1" })).json()).toEqual({ items: [] });
  });

  it.each([
    ["invalid json", "{nope"],
    ["missing claimId", {}],
    ["empty claimId", { claimId: "" }],
    ["non-string claimId", { claimId: 5 }],
    ["oversized claimId", { claimId: "x".repeat(MAX_CLAIM_ID_LENGTH + 1) }],
  ])("rejects %s with 400", async (_name, body) => {
    expect((await post("/outbox/claim", body)).status).toBe(400);
  });

  describe("with a state", () => {
    const seedLive = (key: string) =>
      seedReminder({
        key,
        start_utc: new Date(Date.now() + 70 * MIN).toISOString(),
        deadline_utc: new Date(Date.now() + 60 * MIN).toISOString(),
      });

    it.each([
      ["no state is sent", undefined, { session: "s1", generation: 5 }],
      ["nothing is stored", { session: "s1", generation: 5 }, undefined],
      ["the generation equals the stored one", { session: "s1", generation: 5 }, { session: "s1", generation: 5 }],
      ["the generation is above the stored one", { session: "s1", generation: 6 }, { session: "s1", generation: 5 }],
      ["the session differs", { session: "s2", generation: 0 }, { session: "s1", generation: 5 }],
      ["the session has the longest allowed length", { session: "x".repeat(MAX_STATE_SESSION_LENGTH), generation: 0 }, undefined],
    ])("is served when %s", async (_name, state, stored) => {
      await seedLive("a");
      if (stored) await storeState(stored.session, stored.generation);
      const res = await post("/outbox/claim", { claimId: "run-1", ...(state ? { state } : {}) });
      expect(res.status).toBe(200);
      expect(((await res.json()) as { items: unknown[] }).items).toHaveLength(1);
      expect(await getReminder("a")).toMatchObject({ status: "claimed", claim_id: "run-1", attempts: 1 });
    });

    it("answers 409 with the stored generation when the same session is behind it", async () => {
      await storeState("s1", 5);
      await seedLive("a");
      const res = await post("/outbox/claim", { claimId: "run-1", state: { session: "s1", generation: 4 } });
      expect(res.status).toBe(409);
      expect(await res.json()).toEqual({ error: "stale state", generation: 5 });
    });

    it("claims and sweeps nothing when it answers 409", async () => {
      await storeState("s1", 5);
      await seedLive("a");
      await seedReminder({
        key: "late",
        start_utc: new Date(Date.now() + 5 * MIN).toISOString(),
        deadline_utc: new Date(Date.now() - 5 * MIN).toISOString(),
      });
      await post("/outbox/claim", { claimId: "run-1", state: { session: "s1", generation: 4 } });
      expect(await getReminder("a")).toMatchObject({ status: "queued", claim_id: null, attempts: 0 });
      expect(await getReminder("late")).toMatchObject({ status: "queued", attempts: 0 });
    });

    it("leaves the stored state alone", async () => {
      await storeState("s1", 5);
      await post("/outbox/claim", { claimId: "run-1", state: { session: "s1", generation: 9 } });
      expect(await storedState()).toEqual({ session: "s1", generation: "5" });
    });

    it.each(BAD_STATES)("rejects %s with 400 and claims nothing", async (_name, state) => {
      await seedLive("a");
      expect((await post("/outbox/claim", { claimId: "run-1", state })).status).toBe(400);
      expect(await getReminder("a")).toMatchObject({ status: "queued", attempts: 0 });
    });
  });
});

describe("POST /outbox/ack", () => {
  const claimed = (key: string, claimId = "run-1") =>
    seedReminder({ key, status: "claimed", attempts: 1, claim_id: claimId, claimed_at: new Date(NOW).toISOString() });

  it("applies results and reports how many were applied", async () => {
    await claimed("a");
    await claimed("b");
    await claimed("c");
    const res = await post("/outbox/ack", {
      claimId: "run-1",
      results: [
        { key: "a", status: "sent", messageId: "WAMID.1" },
        { key: "b", status: "failed", error: "closed" },
        { key: "c", status: "rejected", error: "text is not in the reminder layout" },
      ],
    });
    expect(res.status).toBe(200);
    expect(await res.json()).toEqual({ applied: 3 });
    expect(await getReminder("a")).toMatchObject({ status: "sent", message_id: "WAMID.1" });
    expect(await getReminder("b")).toMatchObject({ status: MAX_ATTEMPTS > 1 ? "queued" : "failed", last_error: "closed" });
    expect(await getReminder("c")).toMatchObject({ status: "failed", last_error: "text is not in the reminder layout" });
  });

  it("ignores an ack for a different claimId", async () => {
    await claimed("a", "owner");
    const res = await post("/outbox/ack", { claimId: "other", results: [{ key: "a", status: "sent", messageId: "m" }] });
    expect(await res.json()).toEqual({ applied: 0 });
    expect((await getReminder("a"))?.status).toBe("claimed");
  });

  it.each([
    ["invalid json", "[["],
    ["missing claimId", { results: [] }],
    ["results not an array", { claimId: "c", results: "x" }],
    ["unknown status", { claimId: "c", results: [{ key: "a", status: "done" }] }],
    ["missing key", { claimId: "c", results: [{ status: "sent" }] }],
    ["too many results", { claimId: "c", results: Array.from({ length: MAX_ACK_RESULTS + 1 }, (_, i) => ({ key: `k${i}`, status: "sent" })) }],
  ])("rejects %s with 400", async (_name, body) => {
    expect((await post("/outbox/ack", body)).status).toBe(400);
  });

  describe("with a state", () => {
    const sentResult = { key: "a", status: "sent", messageId: "m1" };
    const ack = (state: unknown, results: unknown[] = [sentResult]) =>
      post("/outbox/ack", { claimId: "run-1", results, ...(state === undefined ? {} : { state }) });

    it("stores the state when none is stored and still reports applied", async () => {
      await claimed("a");
      const res = await ack({ session: "s1", generation: 3 });
      expect(await res.json()).toEqual({ applied: 1 });
      expect(await storedState()).toEqual({ session: "s1", generation: "3" });
      expect((await getReminder("a"))?.status).toBe("sent");
    });

    it("raises the stored generation of the same session", async () => {
      await storeState("s1", 3);
      await ack({ session: "s1", generation: 4 }, []);
      expect(await storedState()).toEqual({ session: "s1", generation: "4" });
    });

    it("compares generations as numbers", async () => {
      await storeState("s1", 9);
      await ack({ session: "s1", generation: 10 }, []);
      expect(await storedState()).toEqual({ session: "s1", generation: "10" });
    });

    it("never lowers the stored generation of the same session", async () => {
      await storeState("s1", 3);
      await ack({ session: "s1", generation: 2 }, []);
      expect(await storedState()).toEqual({ session: "s1", generation: "3" });
    });

    it("keeps the stored generation when the same one arrives again", async () => {
      await storeState("s1", 3);
      await ack({ session: "s1", generation: 3 }, []);
      expect(await storedState()).toEqual({ session: "s1", generation: "3" });
    });

    it("replaces the state of another session even at a lower generation", async () => {
      await storeState("s1", 7);
      await ack({ session: "s2", generation: 0 }, []);
      expect(await storedState()).toEqual({ session: "s2", generation: "0" });
    });

    it("replaces a lone stored generation with the state of the session it carries", async () => {
      await setMeta(env.DB, "state_generation", "5").run();
      await ack({ session: "s", generation: 3 }, []);
      expect(await storedState()).toEqual({ session: "s", generation: "3" });
    });

    it("completes a lone stored session with the generation it carries", async () => {
      await setMeta(env.DB, "state_session", "s").run();
      await ack({ session: "s", generation: 3 }, []);
      expect(await storedState()).toEqual({ session: "s", generation: "3" });
    });

    it("stores the state when the results are empty", async () => {
      expect(await (await ack({ session: "s1", generation: 3 }, [])).json()).toEqual({ applied: 0 });
      expect(await storedState()).toEqual({ session: "s1", generation: "3" });
    });

    it("leaves the stored state alone when none is sent", async () => {
      await storeState("s1", 3);
      await claimed("a");
      await ack(undefined);
      expect(await storedState()).toEqual({ session: "s1", generation: "3" });
      expect((await getReminder("a"))?.status).toBe("sent");
    });

    it("stores nothing when none is sent and nothing is stored", async () => {
      await ack(undefined, []);
      expect(await storedState()).toEqual({ session: null, generation: null });
    });

    it.each(BAD_STATES)("rejects %s with 400 and applies nothing", async (_name, state) => {
      await claimed("a");
      await storeState("s1", 3);
      expect((await ack(state)).status).toBe(400);
      expect((await getReminder("a"))?.status).toBe("claimed");
      expect(await storedState()).toEqual({ session: "s1", generation: "3" });
    });
  });
});
