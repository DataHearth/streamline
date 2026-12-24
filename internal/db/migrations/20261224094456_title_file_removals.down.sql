-- reverse: create index "titletorrentremoval_client_hash" to table: "title_torrent_removals"
DROP INDEX `titletorrentremoval_client_hash`;
-- reverse: create "title_torrent_removals" table
DROP TABLE `title_torrent_removals`;
-- reverse: create index "file_removals_path_key" to table: "file_removals"
DROP INDEX `file_removals_path_key`;
-- reverse: create "file_removals" table
DROP TABLE `file_removals`;
-- reverse: create index "mediafile_path" to table: "media_files"
DROP INDEX `mediafile_path`;
