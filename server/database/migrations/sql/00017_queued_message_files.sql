-- +goose Up
--
-- Images attached to a queued prompt (for a model that takes image input):
-- `files` is the JSON list of inline files sent with the prompt, `images`
-- how many there are, which is all a queue snapshot shows clients (the bytes
-- never go back out over the socket).
ALTER TABLE `queued_messages` ADD COLUMN `files` text NOT NULL DEFAULT '';
ALTER TABLE `queued_messages` ADD COLUMN `images` integer NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE `queued_messages` DROP COLUMN `images`;
ALTER TABLE `queued_messages` DROP COLUMN `files`;
