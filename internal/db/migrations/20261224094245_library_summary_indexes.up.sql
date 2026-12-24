-- drop index "movie_status" from table: "movies"
DROP INDEX `movie_status`;
-- create index "movie_status_monitored" to table: "movies"
CREATE INDEX `movie_status_monitored` ON `movies` (`status`, `monitored`);
-- drop index "episode_status" from table: "episodes"
DROP INDEX `episode_status`;
-- create index "episode_status_monitored_air_date_season_episodes" to table: "episodes"
CREATE INDEX `episode_status_monitored_air_date_season_episodes` ON `episodes` (`status`, `monitored`, `air_date`, `season_episodes`);
-- drop index "album_status" from table: "albums"
DROP INDEX `album_status`;
-- create index "album_status_monitored_release_date" to table: "albums"
CREATE INDEX `album_status_monitored_release_date` ON `albums` (`status`, `monitored`, `release_date`);
