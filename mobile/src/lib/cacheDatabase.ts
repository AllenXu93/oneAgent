import { openDatabaseAsync } from 'expo-sqlite'

export async function openCacheDatabase() {
  const db = await openDatabaseAsync('oneagent-cache.db')
  await db.execAsync(`
    PRAGMA journal_mode = WAL;
    CREATE TABLE IF NOT EXISTS cache (
      scope TEXT NOT NULL,
      kind TEXT NOT NULL,
      key TEXT NOT NULL,
      value TEXT NOT NULL,
      touched INTEGER NOT NULL,
      PRIMARY KEY (scope, kind, key)
    );
    CREATE INDEX IF NOT EXISTS cache_touched ON cache(scope, kind, touched DESC);
  `)
  return db
}
