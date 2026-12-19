-- +goose Up
--
-- image_decoders: vision models that describe images for a station whose own
-- model can't take image input (see station/decode.go). The server sends the
-- images to the decoder and passes its description on as text. One of them
-- is the default; a station can bind its own (stations.image_decoder_id,
-- NULL = use the default). hidden/position: the app's home screen list, like
-- stations'.
CREATE TABLE `image_decoders` (
    `id` integer NOT NULL PRIMARY KEY AUTOINCREMENT,
    `name` text NOT NULL,
    `provider_id` text NOT NULL,
    `model_id` text NOT NULL,
    `prompt` text NOT NULL DEFAULT '',
    `is_default` boolean NOT NULL DEFAULT false,
    `hidden` boolean NOT NULL DEFAULT false,
    `position` integer NOT NULL DEFAULT 0,
    `created_at` datetime NOT NULL,
    `updated_at` datetime NOT NULL
);
CREATE UNIQUE INDEX `idx_image_decoders_name` ON `image_decoders`(`name`);
ALTER TABLE `stations` ADD COLUMN `image_decoder_id` integer NULL;

-- +goose Down
ALTER TABLE `stations` DROP COLUMN `image_decoder_id`;
DROP TABLE IF EXISTS `image_decoders`;
