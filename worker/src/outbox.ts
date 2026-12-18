import { badRequest, isRecord, json, readJson } from "./http.ts";
import { ACK_STATUSES, type AckResult, ackReminders, claimReminders } from "./reminders.ts";
import type { Route } from "./router.ts";
import { type StateFence, staleGeneration } from "./state-fence.ts";

export const MAX_CLAIM_ID_LENGTH = 100;
export const MAX_ACK_RESULTS = 100;
export const MAX_STATE_SESSION_LENGTH = 100;
const STATE_ERROR = "state must be an object with a session string and a non-negative integer generation";

function parseClaimId(value: unknown): string | undefined {
  return typeof value === "string" && value.length > 0 && value.length <= MAX_CLAIM_ID_LENGTH ? value : undefined;
}

function parseState(value: unknown): StateFence | null | undefined {
  if (value === undefined) return undefined;
  if (!isRecord(value)) return null;
  const { session, generation } = value;
  if (typeof session !== "string" || session.length === 0 || session.length > MAX_STATE_SESSION_LENGTH) return null;
  if (typeof generation !== "number" || !Number.isSafeInteger(generation) || generation < 0) return null;
  return { session, generation };
}

const isAckStatus = (value: unknown): value is AckResult["status"] => ACK_STATUSES.some((s) => s === value);

function parseResult(value: unknown): AckResult | undefined {
  if (!isRecord(value)) return undefined;
  const { key, status, messageId, error } = value;
  if (typeof key !== "string" || key.length === 0) return undefined;
  if (!isAckStatus(status)) return undefined;
  if (messageId !== undefined && typeof messageId !== "string") return undefined;
  if (error !== undefined && typeof error !== "string") return undefined;
  return { key, status, messageId, error };
}

export const outboxRoutes: Route[] = [
  {
    method: "POST",
    path: "/outbox/claim",
    secret: "SENDER_TOKEN",
    async handle({ request, env, now }) {
      const body = await readJson(request);
      if (!isRecord(body)) return badRequest("claimId must be a non-empty string up to 100 characters");
      const claimId = parseClaimId(body.claimId);
      if (claimId === undefined) return badRequest("claimId must be a non-empty string up to 100 characters");
      const state = parseState(body.state);
      if (state === null) return badRequest(STATE_ERROR);
      const stale = state ? await staleGeneration(env.DB, state) : null;
      if (stale !== null) return json({ error: "stale state", generation: stale }, 409);
      return json({ items: await claimReminders(env, claimId, now) });
    },
  },
  {
    method: "POST",
    path: "/outbox/ack",
    secret: "SENDER_TOKEN",
    async handle({ request, env, now }) {
      const body = await readJson(request);
      if (!isRecord(body)) return badRequest("body must be a JSON object");
      const claimId = parseClaimId(body.claimId);
      if (claimId === undefined) return badRequest("claimId must be a non-empty string up to 100 characters");
      if (!Array.isArray(body.results) || body.results.length > MAX_ACK_RESULTS) {
        return badRequest(`results must be an array of at most ${MAX_ACK_RESULTS} entries`);
      }
      const results: AckResult[] = [];
      for (const raw of body.results) {
        const parsed = parseResult(raw);
        if (!parsed) return badRequest(`each result needs a key and a status of ${ACK_STATUSES.join(", ")}`);
        results.push(parsed);
      }
      const state = parseState(body.state);
      if (state === null) return badRequest(STATE_ERROR);
      return json({ applied: await ackReminders(env, claimId, results, now, state) });
    },
  },
];
