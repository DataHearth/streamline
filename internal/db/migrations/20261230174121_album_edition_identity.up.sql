-- add column "edition_formats" to table: "albums"
ALTER TABLE `albums` ADD COLUMN `edition_formats` text NULL;
-- add column "edition_country" to table: "albums"
ALTER TABLE `albums` ADD COLUMN `edition_country` text NULL;
-- add column "edition_disambiguation" to table: "albums"
ALTER TABLE `albums` ADD COLUMN `edition_disambiguation` text NULL;
