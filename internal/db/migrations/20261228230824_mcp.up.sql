-- disable the enforcement of foreign-keys constraints
PRAGMA foreign_keys = off;
-- create "new_users" table
CREATE TABLE `new_users` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `create_time` datetime NOT NULL, `update_time` datetime NOT NULL, `email` text NOT NULL, `password_hash` text NULL, `role` text NOT NULL DEFAULT ('member'), `auth_method` text NOT NULL DEFAULT ('local'), `display_name` text NULL, `device_email` text NULL, `failed_login_count` integer NOT NULL DEFAULT (0), `last_failed_login_at` datetime NULL, `locked_until` datetime NULL, `assistant_writes` bool NOT NULL DEFAULT (true));
-- copy rows from old table "users" to new temporary table "new_users"
INSERT INTO `new_users` (`id`, `create_time`, `update_time`, `email`, `password_hash`, `role`, `auth_method`, `display_name`, `device_email`, `failed_login_count`, `last_failed_login_at`, `locked_until`) SELECT `id`, `create_time`, `update_time`, `email`, `password_hash`, `role`, `auth_method`, `display_name`, `device_email`, `failed_login_count`, `last_failed_login_at`, `locked_until` FROM `users`;
-- drop "users" table after copying rows
DROP TABLE `users`;
-- rename temporary table "new_users" to "users"
ALTER TABLE `new_users` RENAME TO `users`;
-- create index "users_email_key" to table: "users"
CREATE UNIQUE INDEX `users_email_key` ON `users` (`email`);
-- create "oauth_grants" table
CREATE TABLE `oauth_grants` (`id` integer NOT NULL PRIMARY KEY AUTOINCREMENT, `create_time` datetime NOT NULL, `update_time` datetime NOT NULL, `client_id` text NOT NULL, `client_name` text NOT NULL, `client_host` text NOT NULL, `scope` text NOT NULL, `access_token_hash` text NOT NULL, `access_expires_at` datetime NOT NULL, `refresh_token_hash` text NOT NULL, `refresh_family_hash` text NOT NULL, `previous_refresh_hash` text NULL, `rotated_at` datetime NULL, `refresh_expires_at` datetime NOT NULL, `last_used_at` datetime NULL, `user_oauth_grants` integer NOT NULL, CONSTRAINT `oauth_grants_users_oauth_grants` FOREIGN KEY (`user_oauth_grants`) REFERENCES `users` (`id`) ON DELETE CASCADE);
-- create index "oauthgrant_access_token_hash" to table: "oauth_grants"
CREATE UNIQUE INDEX `oauthgrant_access_token_hash` ON `oauth_grants` (`access_token_hash`);
-- create index "oauthgrant_refresh_token_hash" to table: "oauth_grants"
CREATE UNIQUE INDEX `oauthgrant_refresh_token_hash` ON `oauth_grants` (`refresh_token_hash`);
-- create index "oauthgrant_refresh_family_hash" to table: "oauth_grants"
CREATE UNIQUE INDEX `oauthgrant_refresh_family_hash` ON `oauth_grants` (`refresh_family_hash`);
-- create index "oauthgrant_client_id_user_oauth_grants" to table: "oauth_grants"
CREATE UNIQUE INDEX `oauthgrant_client_id_user_oauth_grants` ON `oauth_grants` (`client_id`, `user_oauth_grants`);
-- create index "oauthgrant_user_oauth_grants" to table: "oauth_grants"
CREATE INDEX `oauthgrant_user_oauth_grants` ON `oauth_grants` (`user_oauth_grants`);
-- create index "oauthgrant_refresh_expires_at" to table: "oauth_grants"
CREATE INDEX `oauthgrant_refresh_expires_at` ON `oauth_grants` (`refresh_expires_at`);
-- enable back the enforcement of foreign-keys constraints
PRAGMA foreign_keys = on;
