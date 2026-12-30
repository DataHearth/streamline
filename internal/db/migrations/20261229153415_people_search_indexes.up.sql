-- create index "person_name" to table: "persons"
CREATE INDEX `person_name` ON `persons` (`name`);
-- create index "credit_person_credits_movie_credits_tv_show_credits" to table: "credits"
CREATE INDEX `credit_person_credits_movie_credits_tv_show_credits` ON `credits` (`person_credits`, `movie_credits`, `tv_show_credits`) WHERE episode_credits IS NULL;
