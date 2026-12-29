-- add column "track_replacements" to table: "download_records"
ALTER TABLE `download_records` ADD COLUMN `track_replacements` json NULL;
