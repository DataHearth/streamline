-- disable the enforcement of foreign-keys constraints
PRAGMA foreign_keys = off;
-- create "new_media_events" table
CREATE TABLE `new_media_events` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `create_time` datetime NOT NULL, `update_time` datetime NOT NULL, `type` text NOT NULL, `payload` json NULL, `series_root` integer NULL, `book_series_root` integer NULL, `album_events` integer NULL, `artist_events` integer NULL, `book_events` integer NULL, `book_series_events` integer NULL, `episode_events` integer NULL, `movie_events` integer NULL, `tv_show_events` integer NULL, CONSTRAINT `media_events_albums_events` FOREIGN KEY (`album_events`) REFERENCES `albums` (`id`) ON DELETE CASCADE, CONSTRAINT `media_events_artists_events` FOREIGN KEY (`artist_events`) REFERENCES `artists` (`id`) ON DELETE CASCADE, CONSTRAINT `media_events_books_events` FOREIGN KEY (`book_events`) REFERENCES `books` (`id`) ON DELETE CASCADE, CONSTRAINT `media_events_book_series_events` FOREIGN KEY (`book_series_events`) REFERENCES `book_series` (`id`) ON DELETE CASCADE, CONSTRAINT `media_events_episodes_events` FOREIGN KEY (`episode_events`) REFERENCES `episodes` (`id`) ON DELETE CASCADE, CONSTRAINT `media_events_movies_events` FOREIGN KEY (`movie_events`) REFERENCES `movies` (`id`) ON DELETE CASCADE, CONSTRAINT `media_events_tv_shows_events` FOREIGN KEY (`tv_show_events`) REFERENCES `tv_shows` (`id`) ON DELETE CASCADE);
-- copy rows from old table "media_events" to new temporary table "new_media_events"
INSERT INTO `new_media_events` (`id`, `create_time`, `update_time`, `type`, `payload`, `album_events`, `artist_events`, `book_events`, `book_series_events`, `episode_events`, `movie_events`, `tv_show_events`) SELECT `id`, `create_time`, `update_time`, `type`, `payload`, `album_events`, `artist_events`, `book_events`, `book_series_events`, `episode_events`, `movie_events`, `tv_show_events` FROM `media_events`;
-- drop "media_events" table after copying rows
DROP TABLE `media_events`;
-- rename temporary table "new_media_events" to "media_events"
ALTER TABLE `new_media_events` RENAME TO `media_events`;
-- Fill the History roots of the existing rows: the show of a series or
-- episode event, the book series of a book series or volume event. An
-- episode's season and a book's series are set when the row is created and
-- never change, so this is what the MediaEvent create hook in internal/db
-- writes. It runs before the indexes are built so each is built once.
UPDATE `media_events` SET `series_root` = `tv_show_events`
  WHERE `tv_show_events` IS NOT NULL;
UPDATE `media_events` SET `series_root` = (
    SELECT `seasons`.`tv_show_seasons` FROM `episodes`
    JOIN `seasons` ON `seasons`.`id` = `episodes`.`season_episodes`
    WHERE `episodes`.`id` = `media_events`.`episode_events`)
  WHERE `episode_events` IS NOT NULL;
UPDATE `media_events` SET `book_series_root` = `book_series_events`
  WHERE `book_series_events` IS NOT NULL;
UPDATE `media_events` SET `book_series_root` = (
    SELECT `books`.`book_series_volumes` FROM `books`
    WHERE `books`.`id` = `media_events`.`book_events`)
  WHERE `book_events` IS NOT NULL;
-- create index "mediaevent_create_time" to table: "media_events"
CREATE INDEX `mediaevent_create_time` ON `media_events` (`create_time`);
-- create index "mediaevent_type_create_time" to table: "media_events"
CREATE INDEX `mediaevent_type_create_time` ON `media_events` (`type`, `create_time`);
-- create index "mediaevent_movie_events" to table: "media_events"
CREATE INDEX `mediaevent_movie_events` ON `media_events` (`movie_events`);
-- create index "mediaevent_episode_events" to table: "media_events"
CREATE INDEX `mediaevent_episode_events` ON `media_events` (`episode_events`);
-- create index "mediaevent_tv_show_events" to table: "media_events"
CREATE INDEX `mediaevent_tv_show_events` ON `media_events` (`tv_show_events`);
-- create index "mediaevent_book_events" to table: "media_events"
CREATE INDEX `mediaevent_book_events` ON `media_events` (`book_events`);
-- create index "mediaevent_book_series_events" to table: "media_events"
CREATE INDEX `mediaevent_book_series_events` ON `media_events` (`book_series_events`);
-- create index "mediaevent_artist_events_create_time" to table: "media_events"
CREATE INDEX `mediaevent_artist_events_create_time` ON `media_events` (`artist_events`, `create_time`) WHERE artist_events IS NOT NULL;
-- create index "mediaevent_album_events_create_time" to table: "media_events"
CREATE INDEX `mediaevent_album_events_create_time` ON `media_events` (`album_events`, `create_time`) WHERE album_events IS NOT NULL;
-- create index "mediaevent_series_root_create_time" to table: "media_events"
CREATE INDEX `mediaevent_series_root_create_time` ON `media_events` (`series_root`, `create_time`) WHERE series_root IS NOT NULL;
-- create index "mediaevent_book_series_root_create_time" to table: "media_events"
CREATE INDEX `mediaevent_book_series_root_create_time` ON `media_events` (`book_series_root`, `create_time`) WHERE book_series_root IS NOT NULL;
-- enable back the enforcement of foreign-keys constraints
PRAGMA foreign_keys = on;
