-- +goose Up
--
-- What used to be fixed in the decode request is now per decoder: how long
-- a description may be, its temperature, and how long to wait (the model
-- may have to load first).
ALTER TABLE `image_decoders` ADD COLUMN `max_tokens` integer NOT NULL DEFAULT 1024;
ALTER TABLE `image_decoders` ADD COLUMN `temperature` real NOT NULL DEFAULT 0.2;
ALTER TABLE `image_decoders` ADD COLUMN `timeout_seconds` integer NOT NULL DEFAULT 300;

-- tool_settings: the agent tools super-badger offers opencode through its
-- plugin (station/tools.go): whether each is on, and its settings (JSON
-- object of strings: endpoint, model, ...). A tool without a row uses its
-- defaults.
CREATE TABLE `tool_settings` (
    `name` text NOT NULL PRIMARY KEY,
    `enabled` boolean NOT NULL,
    `config` text NOT NULL DEFAULT '{}',
    `updated_at` datetime NOT NULL
);

-- +goose Down
DROP TABLE IF EXISTS `tool_settings`;
ALTER TABLE `image_decoders` DROP COLUMN `timeout_seconds`;
ALTER TABLE `image_decoders` DROP COLUMN `temperature`;
ALTER TABLE `image_decoders` DROP COLUMN `max_tokens`;
