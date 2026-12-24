-- disable the enforcement of foreign-keys constraints
PRAGMA foreign_keys = off;
-- create "new_title_torrent_removals" table
CREATE TABLE `new_title_torrent_removals` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `create_time` datetime NOT NULL, `update_time` datetime NOT NULL, `client` text NOT NULL, `hash` text NOT NULL, `stalled` bool NOT NULL DEFAULT (false), `by_hand` bool NOT NULL DEFAULT (false));
-- copy rows from old table "title_torrent_removals" to new temporary table "new_title_torrent_removals"
INSERT INTO `new_title_torrent_removals` (`id`, `create_time`, `update_time`, `client`, `hash`) SELECT `id`, `create_time`, `update_time`, `client`, `hash` FROM `title_torrent_removals`;
-- drop "title_torrent_removals" table after copying rows
DROP TABLE `title_torrent_removals`;
-- rename temporary table "new_title_torrent_removals" to "title_torrent_removals"
ALTER TABLE `new_title_torrent_removals` RENAME TO `title_torrent_removals`;
-- create index "titletorrentremoval_client_hash" to table: "title_torrent_removals"
CREATE UNIQUE INDEX `titletorrentremoval_client_hash` ON `title_torrent_removals` (`client`, `hash`);
-- create "new_download_records" table
CREATE TABLE `new_download_records` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `create_time` datetime NOT NULL, `update_time` datetime NOT NULL, `title` text NOT NULL, `quality` text NULL, `size` integer NULL, `status` text NOT NULL DEFAULT ('downloading'), `torrent_hash` text NULL, `release_group` text NULL, `save_path` text NULL, `import_attempts` integer NOT NULL DEFAULT (0), `failure_reason` text NULL, `imported_at` datetime NULL, `indexer_name` text NULL, `download_client_name` text NULL, `replace_mode` text NOT NULL DEFAULT ('none'), `hold_reasons` json NULL, `held_build` text NULL, `reverified_reasons` json NULL, `verification_bypassed` bool NOT NULL DEFAULT (false), `track_assignments` json NULL, `folder_assignments` json NULL, `selected_files` json NULL, `selected_bytes` integer NULL, `selection_state` text NOT NULL DEFAULT ('skipped'), `book_kind` text NULL, `scope` text NULL, `rejected` bool NOT NULL DEFAULT (false), `rejected_at` datetime NULL, `rejected_reason` text NULL, `uploaded` bool NOT NULL DEFAULT (false), `progress_bytes` integer NOT NULL DEFAULT (0), `idle_seconds` integer NOT NULL DEFAULT (0), `automatic` bool NOT NULL DEFAULT (false), `replacements` integer NOT NULL DEFAULT (0), `replace_searched_at` datetime NULL, `replaced_by` text NULL, `album_download_records` integer NULL, `artist_download_records` integer NULL, `book_download_records` integer NULL, `episode_download_records` integer NULL, `movie_download_records` integer NULL, `track_download_records` integer NULL, CONSTRAINT `download_records_albums_download_records` FOREIGN KEY (`album_download_records`) REFERENCES `albums` (`id`) ON DELETE SET NULL, CONSTRAINT `download_records_artists_download_records` FOREIGN KEY (`artist_download_records`) REFERENCES `artists` (`id`) ON DELETE SET NULL, CONSTRAINT `download_records_books_download_records` FOREIGN KEY (`book_download_records`) REFERENCES `books` (`id`) ON DELETE SET NULL, CONSTRAINT `download_records_episodes_anchored_download_records` FOREIGN KEY (`episode_download_records`) REFERENCES `episodes` (`id`) ON DELETE SET NULL, CONSTRAINT `download_records_movies_download_records` FOREIGN KEY (`movie_download_records`) REFERENCES `movies` (`id`) ON DELETE SET NULL, CONSTRAINT `download_records_tracks_download_records` FOREIGN KEY (`track_download_records`) REFERENCES `tracks` (`id`) ON DELETE SET NULL);
-- copy rows from old table "download_records" to new temporary table "new_download_records"
INSERT INTO `new_download_records` (`id`, `create_time`, `update_time`, `title`, `quality`, `size`, `status`, `torrent_hash`, `release_group`, `save_path`, `import_attempts`, `failure_reason`, `imported_at`, `indexer_name`, `download_client_name`, `replace_mode`, `hold_reasons`, `held_build`, `reverified_reasons`, `verification_bypassed`, `track_assignments`, `folder_assignments`, `selected_files`, `selected_bytes`, `selection_state`, `book_kind`, `scope`, `rejected`, `rejected_at`, `rejected_reason`, `uploaded`, `progress_bytes`, `idle_seconds`, `album_download_records`, `artist_download_records`, `book_download_records`, `episode_download_records`, `movie_download_records`, `track_download_records`) SELECT `id`, `create_time`, `update_time`, `title`, `quality`, `size`, `status`, `torrent_hash`, `release_group`, `save_path`, `import_attempts`, `failure_reason`, `imported_at`, `indexer_name`, `download_client_name`, `replace_mode`, `hold_reasons`, `held_build`, `reverified_reasons`, `verification_bypassed`, `track_assignments`, `folder_assignments`, `selected_files`, `selected_bytes`, `selection_state`, `book_kind`, `scope`, `rejected`, `rejected_at`, `rejected_reason`, `uploaded`, `progress_bytes`, `idle_seconds`, `album_download_records`, `artist_download_records`, `book_download_records`, `episode_download_records`, `movie_download_records`, `track_download_records` FROM `download_records`;
-- drop "download_records" table after copying rows
DROP TABLE `download_records`;
-- rename temporary table "new_download_records" to "download_records"
ALTER TABLE `new_download_records` RENAME TO `download_records`;
-- create index "downloadrecord_selection_state" to table: "download_records"
CREATE INDEX `downloadrecord_selection_state` ON `download_records` (`selection_state`);
-- create index "downloadrecord_status" to table: "download_records"
CREATE INDEX `downloadrecord_status` ON `download_records` (`status`);
-- create index "downloadrecord_torrent_hash" to table: "download_records"
CREATE INDEX `downloadrecord_torrent_hash` ON `download_records` (`torrent_hash`);
-- create index "downloadrecord_update_time_id" to table: "download_records"
CREATE INDEX `downloadrecord_update_time_id` ON `download_records` (`update_time`, `id`);
-- create index "downloadrecord_movie_download_records" to table: "download_records"
CREATE INDEX `downloadrecord_movie_download_records` ON `download_records` (`movie_download_records`);
-- create index "downloadrecord_episode_download_records" to table: "download_records"
CREATE INDEX `downloadrecord_episode_download_records` ON `download_records` (`episode_download_records`);
-- create index "downloadrecord_artist_download_records" to table: "download_records"
CREATE INDEX `downloadrecord_artist_download_records` ON `download_records` (`artist_download_records`);
-- create index "downloadrecord_album_download_records" to table: "download_records"
CREATE INDEX `downloadrecord_album_download_records` ON `download_records` (`album_download_records`);
-- create index "downloadrecord_track_download_records" to table: "download_records"
CREATE INDEX `downloadrecord_track_download_records` ON `download_records` (`track_download_records`);
-- create index "downloadrecord_book_download_records" to table: "download_records"
CREATE INDEX `downloadrecord_book_download_records` ON `download_records` (`book_download_records`);
-- enable back the enforcement of foreign-keys constraints
PRAGMA foreign_keys = on;
