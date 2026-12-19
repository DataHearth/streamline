-- add column "reverified_reasons" to table: "download_records"
ALTER TABLE `download_records` ADD COLUMN `reverified_reasons` json NULL;
