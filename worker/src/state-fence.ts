import { setMeta } from "./meta.ts";

export interface StateFence {
  session: string;
  generation: number;
}

const SESSION_KEY = "state_session";
const GENERATION_KEY = "state_generation";

export const storedStateStatement = (db: D1Database): D1PreparedStatement =>
  db.prepare("SELECT k, v FROM meta WHERE k IN (?1, ?2)").bind(SESSION_KEY, GENERATION_KEY);

export async function staleGeneration(db: D1Database, state: StateFence): Promise<number | null> {
  const { results } = await storedStateStatement(db).all<{ k: string; v: string }>();
  const stored = new Map(results.map((r) => [r.k, r.v]));
  const generation = Number(stored.get(GENERATION_KEY));
  return stored.get(SESSION_KEY) === state.session && generation > state.generation ? generation : null;
}

export const storeStateStatements = (db: D1Database, state: StateFence): D1PreparedStatement[] => [
  db
    .prepare(
      "INSERT INTO meta (k, v) VALUES (?1, ?2) ON CONFLICT(k) DO UPDATE SET v = excluded.v " +
        "WHERE (SELECT v FROM meta WHERE k = ?3) IS NOT ?4 OR CAST(v AS INTEGER) < CAST(excluded.v AS INTEGER)",
    )
    .bind(GENERATION_KEY, String(state.generation), SESSION_KEY, state.session),
  setMeta(db, SESSION_KEY, state.session),
];
