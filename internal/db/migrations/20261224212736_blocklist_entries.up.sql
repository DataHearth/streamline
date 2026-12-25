-- add column "rejected_at" to table: "download_records"
ALTER TABLE `download_records` ADD COLUMN `rejected_at` datetime NULL;
-- add column "rejected_reason" to table: "download_records"
ALTER TABLE `download_records` ADD COLUMN `rejected_reason` text NULL;
-- backfill: a rejected record was last written when it was rejected, and its
-- failure reason is one of the few this code composes, so both columns can be
-- told for the entries that exist. Its files went with its torrent (an upload's
-- with its staging folder), so the path to them goes too: allowed again, the
-- record would otherwise offer to import them once more.
UPDATE `download_records` SET
  `rejected_at` = `update_time`,
  `rejected_reason` = CASE
    WHEN `failure_reason` LIKE 'rejected by user%' THEN 'held'
    WHEN `failure_reason` LIKE 'release is a disc image%' THEN 'unusable'
    ELSE 'by_hand'
  END,
  `save_path` = NULL
WHERE `rejected` = 1;
