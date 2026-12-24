-- reverse: add column "rejected_reason" to table: "download_records"
ALTER TABLE `download_records` DROP COLUMN `rejected_reason`;
-- reverse: add column "rejected_at" to table: "download_records"
ALTER TABLE `download_records` DROP COLUMN `rejected_at`;
