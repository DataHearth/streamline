-- reverse: create index "album_status_monitored_release_date" to table: "albums"
DROP INDEX `album_status_monitored_release_date`;
-- reverse: drop index "album_status" from table: "albums"
CREATE INDEX `album_status` ON `albums` (`status`);
-- reverse: create index "episode_status_monitored_air_date_season_episodes" to table: "episodes"
DROP INDEX `episode_status_monitored_air_date_season_episodes`;
-- reverse: drop index "episode_status" from table: "episodes"
CREATE INDEX `episode_status` ON `episodes` (`status`);
-- reverse: create index "movie_status_monitored" to table: "movies"
DROP INDEX `movie_status_monitored`;
-- reverse: drop index "movie_status" from table: "movies"
CREATE INDEX `movie_status` ON `movies` (`status`);
