-- create index "mediafile_path" to table: "media_files"
CREATE INDEX `mediafile_path` ON `media_files` (`path`);
-- create "file_removals" table
CREATE TABLE `file_removals` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `create_time` datetime NOT NULL, `update_time` datetime NOT NULL, `path` text NOT NULL, `root` text NOT NULL, `size` integer NULL, `mtime` integer NULL);
-- create index "file_removals_path_key" to table: "file_removals"
CREATE UNIQUE INDEX `file_removals_path_key` ON `file_removals` (`path`);
-- create "title_torrent_removals" table
CREATE TABLE `title_torrent_removals` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `create_time` datetime NOT NULL, `update_time` datetime NOT NULL, `client` text NOT NULL, `hash` text NOT NULL);
-- create index "titletorrentremoval_client_hash" to table: "title_torrent_removals"
CREATE UNIQUE INDEX `titletorrentremoval_client_hash` ON `title_torrent_removals` (`client`, `hash`);
