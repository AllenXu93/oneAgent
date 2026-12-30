import { randomUUID } from 'node:crypto'
import { check } from './errors.js'

// Journal delivery order, independent of when each request began. An alarm
// that stays quiet never writes an inbox answer, so it cannot raise a banner.
export function prepareAlerts(e) {
  const record = `
    INSERT OR IGNORE INTO assistant_alerts(message,thread,kind,at)
    SELECT NEW.id,NEW.thread,CASE
      WHEN json_extract(NEW.answer,'$.attention') OR json_extract(NEW.answer,'$.error') IS NOT NULL THEN 'attention'
      WHEN NEW.id GLOB 'timer:*' THEN 'alarm'
      ELSE 'report' END,CAST(unixepoch('subsec')*1000 AS INTEGER)
    FROM assistant_threads WHERE id=NEW.thread AND archived=0
    AND (NEW.id GLOB 'timer:*' OR NEW.id GLOB 'watch:*' OR NEW.id GLOB 'agent/*');
  `
  e.db.exec(`
    CREATE TABLE IF NOT EXISTS assistant_identity(thread TEXT PRIMARY KEY,avatar INTEGER NOT NULL);
    INSERT OR IGNORE INTO assistant_identity SELECT id,abs(random()%36)+1 FROM assistant_threads;
    CREATE TABLE IF NOT EXISTS assistant_stream(id INTEGER PRIMARY KEY,scope TEXT NOT NULL);
    CREATE TABLE IF NOT EXISTS assistant_alerts(seq INTEGER PRIMARY KEY AUTOINCREMENT,message TEXT UNIQUE,thread TEXT,kind TEXT,at INTEGER);
    CREATE TRIGGER IF NOT EXISTS assistant_alert_insert AFTER INSERT ON inbox
      WHEN NEW.answer IS NOT NULL AND json_valid(NEW.answer) BEGIN ${record} END;
    CREATE TRIGGER IF NOT EXISTS assistant_alert_ready AFTER UPDATE OF answer ON inbox
      WHEN OLD.answer IS NULL AND NEW.answer IS NOT NULL AND json_valid(NEW.answer) BEGIN ${record} END;
  `)
  e.sql('INSERT OR IGNORE INTO assistant_stream VALUES(1,?)').run(randomUUID())
  const { scope } = e.sql('SELECT scope FROM assistant_stream WHERE id=1').get()
  return (after = 0, expected) => {
    check(Number.isSafeInteger(after) && after >= 0, '提醒游标无效')
    const high = e.sql('SELECT coalesce(max(seq),0)+1 AS pos FROM assistant_alerts').get().pos
    const items =
      after && after <= high && (!expected || expected === scope)
        ? e
            .sql(
              `SELECT a.seq+1 AS id,a.thread,a.kind,a.at,t.title
       FROM assistant_alerts a JOIN assistant_threads t ON t.id=a.thread
       WHERE a.seq>=? AND t.archived=0 ORDER BY a.seq LIMIT 64`,
            )
            .all(after)
        : []
    return { scope, items, next: items.length === 64 ? items.at(-1).id : high }
  }
}
