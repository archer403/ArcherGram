-- ArcherGram: gift catalogue, Stars balances, saved (received) gifts and gift payment forms
CREATE TABLE IF NOT EXISTS `archer_star_gifts` (
  `id` bigint NOT NULL,
  `title` varchar(64) NOT NULL DEFAULT '',
  `stars` bigint NOT NULL,
  `convert_stars` bigint NOT NULL DEFAULT 0,
  `limited` tinyint(1) NOT NULL DEFAULT 0,
  `availability_total` int NOT NULL DEFAULT 0,
  `availability_remains` int NOT NULL DEFAULT 0,
  `document_id` bigint NOT NULL,
  `access_hash` bigint NOT NULL,
  `doc_size` bigint NOT NULL,
  `mime_type` varchar(64) NOT NULL,
  `width` int NOT NULL,
  `height` int NOT NULL,
  `duration` double NOT NULL DEFAULT 0,
  `emoji` varchar(16) NOT NULL DEFAULT '',
  `sort_order` int NOT NULL DEFAULT 0,
  `date_created` int NOT NULL DEFAULT 0,
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS `archer_stars_balance` (
  `user_id` bigint NOT NULL,
  `balance` bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (`user_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS `archer_saved_gifts` (
  `id` bigint NOT NULL AUTO_INCREMENT,
  `owner_id` bigint NOT NULL,
  `from_id` bigint NOT NULL,
  `gift_id` bigint NOT NULL,
  `message` varchar(255) NOT NULL DEFAULT '',
  `name_hidden` tinyint(1) NOT NULL DEFAULT 0,
  `unsaved` tinyint(1) NOT NULL DEFAULT 0,
  `date` int NOT NULL,
  PRIMARY KEY (`id`),
  KEY `owner_id` (`owner_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS `archer_payment_forms` (
  `form_id` bigint NOT NULL,
  `user_id` bigint NOT NULL,
  `peer_id` bigint NOT NULL,
  `gift_id` bigint NOT NULL,
  `message` varchar(255) NOT NULL DEFAULT '',
  `hide_name` tinyint(1) NOT NULL DEFAULT 0,
  `stars` bigint NOT NULL,
  `used` tinyint(1) NOT NULL DEFAULT 0,
  `created` bigint NOT NULL,
  PRIMARY KEY (`form_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- numbers of the founder (OWNER_TELEGRAM_ID in the ArcherGram API): free gifts + verified mark
CREATE TABLE IF NOT EXISTS `archer_owner_phones` (
  `phone` varchar(32) NOT NULL,
  `created` bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (`phone`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- GiftService (GiftChanges API): Telegram gifts are shown view-only, with their animations and details cached
ALTER TABLE `archer_star_gifts` ADD COLUMN `source` varchar(16) NOT NULL DEFAULT 'archergram';
ALTER TABLE `archer_star_gifts` ADD COLUMN `preview_only` tinyint(1) NOT NULL DEFAULT 0;
CREATE TABLE IF NOT EXISTS `archer_tg_docs` (
  `doc_key` varchar(191) NOT NULL,
  `document_id` bigint NOT NULL,
  `access_hash` bigint NOT NULL,
  `doc_size` bigint NOT NULL,
  `created` bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (`doc_key`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS `archer_tg_cache` (
  `cache_key` varchar(191) NOT NULL,
  `body` mediumtext NOT NULL,
  `fetched_at` bigint NOT NULL,
  PRIMARY KEY (`cache_key`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- stage 1: message id of the gift in the owner's chat (pin / hide / convert from the client) and pinning
ALTER TABLE `archer_saved_gifts` ADD COLUMN `msg_id` int NOT NULL DEFAULT 0;
ALTER TABLE `archer_saved_gifts` ADD COLUMN `pinned` int NOT NULL DEFAULT 0;

-- stage 2: unique (upgraded) gifts
CREATE TABLE IF NOT EXISTS `archer_unique_gifts` (
  `id` bigint NOT NULL,
  `gift_id` bigint NOT NULL,
  `num` int NOT NULL,
  `slug` varchar(96) NOT NULL,
  `title` varchar(64) NOT NULL,
  `owner_id` bigint NOT NULL,
  `saved_id` bigint NOT NULL,
  `model_name` varchar(64) NOT NULL,
  `model_permille` int NOT NULL,
  `pattern_name` varchar(64) NOT NULL,
  `pattern_permille` int NOT NULL,
  `backdrop_name` varchar(64) NOT NULL,
  `backdrop_id` int NOT NULL,
  `center_color` int NOT NULL,
  `edge_color` int NOT NULL,
  `pattern_color` int NOT NULL,
  `text_color` int NOT NULL,
  `backdrop_permille` int NOT NULL,
  `created` int NOT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `slug` (`slug`),
  KEY `owner_id` (`owner_id`),
  KEY `gift_id` (`gift_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
ALTER TABLE `archer_saved_gifts` ADD COLUMN `unique_id` bigint NOT NULL DEFAULT 0;
ALTER TABLE `archer_saved_gifts` ADD COLUMN `prepaid_upgrade` tinyint(1) NOT NULL DEFAULT 0;
ALTER TABLE `archer_payment_forms` ADD COLUMN `kind` varchar(16) NOT NULL DEFAULT 'gift';
ALTER TABLE `archer_payment_forms` ADD COLUMN `saved_id` bigint NOT NULL DEFAULT 0;
ALTER TABLE `archer_payment_forms` ADD COLUMN `include_upgrade` tinyint(1) NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS archer_app_update (
  id INT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  version VARCHAR(32) NOT NULL,
  notes TEXT NOT NULL,
  document_id BIGINT NOT NULL,
  access_hash BIGINT NOT NULL,
  doc_size BIGINT NOT NULL,
  file_name VARCHAR(128) NOT NULL,
  created INT NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS archer_user_collectible (
  user_id BIGINT NOT NULL PRIMARY KEY,
  collectible_id BIGINT NOT NULL,
  document_id BIGINT NOT NULL,
  title VARCHAR(128) NOT NULL,
  slug VARCHAR(128) NOT NULL,
  pattern_document_id BIGINT NOT NULL DEFAULT 0,
  center_color INT NOT NULL DEFAULT 0,
  edge_color INT NOT NULL DEFAULT 0,
  pattern_color INT NOT NULL DEFAULT 0,
  text_color INT NOT NULL DEFAULT 0,
  until INT NOT NULL DEFAULT 0
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
CREATE TABLE IF NOT EXISTS archer_stars_tx (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  user_id BIGINT NOT NULL, peer_id BIGINT NOT NULL DEFAULT 0, amount BIGINT NOT NULL, ton TINYINT NOT NULL DEFAULT 0,
  kind VARCHAR(32) NOT NULL, title VARCHAR(128) NOT NULL DEFAULT '', gift_id BIGINT NOT NULL DEFAULT 0, date INT NOT NULL,
  KEY idx_user (user_id, ton, id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS archer_user_extra (user_id BIGINT NOT NULL PRIMARY KEY, rating_bonus BIGINT NOT NULL DEFAULT 0) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
CREATE TABLE IF NOT EXISTS archer_user_badge (user_id BIGINT NOT NULL PRIMARY KEY, icon BIGINT NOT NULL, text VARCHAR(256) NOT NULL DEFAULT '', badge_key VARCHAR(32) NOT NULL DEFAULT '') ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
CREATE TABLE IF NOT EXISTS archer_owner_excluded (phone VARCHAR(32) NOT NULL PRIMARY KEY, created INT NOT NULL DEFAULT 0) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
CREATE TABLE IF NOT EXISTS archer_kv (k VARCHAR(64) NOT NULL PRIMARY KEY, v TEXT NOT NULL) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
ALTER TABLE archer_stars_balance ADD COLUMN ton_nanos BIGINT NOT NULL DEFAULT 0;
CREATE TABLE IF NOT EXISTS archer_service_log (id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY, admin_id BIGINT NOT NULL, target BIGINT NOT NULL, title VARCHAR(256) NOT NULL DEFAULT '', text TEXT NOT NULL, date INT NOT NULL) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS archer_bans (phone VARCHAR(32) NOT NULL PRIMARY KEY, user_id BIGINT NOT NULL DEFAULT 0, reason VARCHAR(256) NOT NULL DEFAULT '', admin_id BIGINT NOT NULL DEFAULT 0, created INT NOT NULL, KEY idx_user (user_id)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS archer_frozen (user_id BIGINT NOT NULL PRIMARY KEY, since_date BIGINT NOT NULL, until_date BIGINT NOT NULL) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS archer_appeals (id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY, phone VARCHAR(32) NOT NULL, user_id BIGINT NOT NULL DEFAULT 0, text TEXT NOT NULL, contact VARCHAR(128) NOT NULL DEFAULT '', status VARCHAR(16) NOT NULL DEFAULT 'new', created INT NOT NULL, KEY idx_phone (phone)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
ALTER TABLE archer_app_update ADD COLUMN build INT NOT NULL DEFAULT 0;
CREATE TABLE IF NOT EXISTS archer_sticker_sets (id BIGINT NOT NULL PRIMARY KEY, access_hash BIGINT NOT NULL, short_name VARCHAR(64) NOT NULL, title VARCHAR(128) NOT NULL DEFAULT '', kind VARCHAR(16) NOT NULL DEFAULT 'regular', animated TINYINT NOT NULL DEFAULT 0, videos TINYINT NOT NULL DEFAULT 0, count INT NOT NULL DEFAULT 0, published TINYINT NOT NULL DEFAULT 1, source VARCHAR(32) NOT NULL DEFAULT '', created INT NOT NULL DEFAULT 0, synced INT NOT NULL DEFAULT 0, UNIQUE KEY uk_name (short_name)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS archer_stickers (doc_id BIGINT NOT NULL PRIMARY KEY, set_id BIGINT NOT NULL, pos INT NOT NULL DEFAULT 0, emoji VARCHAR(32) NOT NULL DEFAULT '', src_file_unique_id VARCHAR(64) NOT NULL DEFAULT '', src_custom_emoji_id BIGINT NOT NULL DEFAULT 0, mime VARCHAR(64) NOT NULL DEFAULT '', w INT NOT NULL DEFAULT 0, h INT NOT NULL DEFAULT 0, size BIGINT NOT NULL DEFAULT 0, created INT NOT NULL DEFAULT 0, KEY idx_set (set_id, pos), KEY idx_emoji (emoji), KEY idx_src (src_file_unique_id)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS archer_sticker_queue (kind VARCHAR(8) NOT NULL, value VARCHAR(64) NOT NULL, status VARCHAR(8) NOT NULL DEFAULT 'new', tries INT NOT NULL DEFAULT 0, created INT NOT NULL DEFAULT 0, PRIMARY KEY (kind, value)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS archer_sticker_log (id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY, ref VARCHAR(255) NOT NULL, status VARCHAR(8) NOT NULL, message VARCHAR(512) NOT NULL DEFAULT '', date INT NOT NULL) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS archer_user_sticker_removed (user_id BIGINT NOT NULL, set_id BIGINT NOT NULL, date INT NOT NULL DEFAULT 0, PRIMARY KEY (user_id, set_id)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS archer_wallet_card (user_id BIGINT NOT NULL PRIMARY KEY, bg_unique_id BIGINT NOT NULL DEFAULT 0, items TEXT NOT NULL, updated INT NOT NULL DEFAULT 0) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
CREATE TABLE IF NOT EXISTS archer_card_media (doc_id BIGINT NOT NULL PRIMARY KEY, user_id BIGINT NOT NULL, mime VARCHAR(64) NOT NULL, size BIGINT NOT NULL DEFAULT 0, created INT NOT NULL DEFAULT 0, KEY idx_user (user_id)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
ALTER TABLE archer_star_gifts ADD COLUMN hidden TINYINT(1) NOT NULL DEFAULT 0;
ALTER TABLE archer_stickers ADD COLUMN text_color TINYINT(1) NOT NULL DEFAULT 0;
-- q20: ArcherGram Market - collectible usernames (issued by the administration; none yet)
CREATE TABLE IF NOT EXISTS archer_collectible_usernames (username VARCHAR(32) NOT NULL PRIMARY KEY, owner_id BIGINT NOT NULL DEFAULT 0, created INT NOT NULL DEFAULT 0, KEY idx_owner (owner_id)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
-- q22: trading of collectibles - resale price and the history of every collectible
ALTER TABLE archer_unique_gifts ADD COLUMN resell_amount BIGINT NOT NULL DEFAULT 0;
ALTER TABLE archer_unique_gifts ADD COLUMN resell_ton TINYINT(1) NOT NULL DEFAULT 0;
CREATE TABLE IF NOT EXISTS archer_gift_history (id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY, unique_id BIGINT NOT NULL, kind VARCHAR(16) NOT NULL, from_id BIGINT NOT NULL DEFAULT 0, to_id BIGINT NOT NULL DEFAULT 0, amount BIGINT NOT NULL DEFAULT 0, ton TINYINT(1) NOT NULL DEFAULT 0, date INT NOT NULL, KEY idx_unique (unique_id, id)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
-- q24: @BotFather conversation state
CREATE TABLE IF NOT EXISTS archer_botfather_state (user_id BIGINT NOT NULL PRIMARY KEY, state VARCHAR(32) NOT NULL DEFAULT '', bot_id BIGINT NOT NULL DEFAULT 0, data VARCHAR(512) NOT NULL DEFAULT '', updated INT NOT NULL DEFAULT 0) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
-- q25: columns of the bots table that the teamgram code reads but its published schema lacks (bots were not loaded)
ALTER TABLE bots ADD COLUMN bot_attach_menu TINYINT(1) NOT NULL DEFAULT 0;
ALTER TABLE bots ADD COLUMN attach_menu_enabled TINYINT(1) NOT NULL DEFAULT 0;
ALTER TABLE bots ADD COLUMN bot_business TINYINT(1) NOT NULL DEFAULT 0;
ALTER TABLE bots ADD COLUMN bot_has_main_app TINYINT(1) NOT NULL DEFAULT 0;
ALTER TABLE bots ADD COLUMN bot_active_users INT NOT NULL DEFAULT 0;
ALTER TABLE bots ADD COLUMN has_menu_button TINYINT(1) NOT NULL DEFAULT 0;
ALTER TABLE bots ADD COLUMN menu_button_text VARCHAR(512) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '';
ALTER TABLE bots ADD COLUMN menu_button_url VARCHAR(512) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '';
ALTER TABLE bots ADD COLUMN bot_can_edit TINYINT(1) NOT NULL DEFAULT 0;
ALTER TABLE bots ADD COLUMN has_preview_medias TINYINT(1) NOT NULL DEFAULT 0;
ALTER TABLE bots ADD COLUMN description_photo_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE bots ADD COLUMN description_document_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE bots ADD COLUMN main_app_url VARCHAR(512) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '';
ALTER TABLE bots ADD COLUMN has_app_settings TINYINT(1) NOT NULL DEFAULT 0;
ALTER TABLE bots ADD COLUMN placeholder_path VARCHAR(512) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '';
ALTER TABLE bots ADD COLUMN background_color INT NOT NULL DEFAULT 0;
ALTER TABLE bots ADD COLUMN background_dark_color INT NOT NULL DEFAULT 0;
ALTER TABLE bots ADD COLUMN header_color INT NOT NULL DEFAULT 0;
ALTER TABLE bots ADD COLUMN header_dark_color INT NOT NULL DEFAULT 0;
ALTER TABLE bots ADD COLUMN privacy_policy_url VARCHAR(512) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '';
ALTER TABLE bots ADD COLUMN mode INT NOT NULL DEFAULT 0;
-- bots get a unique non-phone placeholder in users.phone (the column is unique)
UPDATE users SET phone = CONCAT('bot:', id) WHERE user_type = 3 AND phone = '';
