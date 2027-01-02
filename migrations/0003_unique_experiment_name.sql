-- Keep the newest row for each name. A created_at tie keeps the greatest id.
-- Litmus experiments for the deleted ids are left in place.
DELETE FROM experiments AS older
USING experiments AS newer
WHERE older.name = newer.name
  AND (
    older.created_at < newer.created_at
    OR (older.created_at = newer.created_at AND older.id < newer.id)
  );

CREATE UNIQUE INDEX experiments_name_unique ON experiments (name);
