-- reverse: add column "edition_disambiguation" to table: "albums"
ALTER TABLE `albums` DROP COLUMN `edition_disambiguation`;
-- reverse: add column "edition_country" to table: "albums"
ALTER TABLE `albums` DROP COLUMN `edition_country`;
-- reverse: add column "edition_formats" to table: "albums"
ALTER TABLE `albums` DROP COLUMN `edition_formats`;
