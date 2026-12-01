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
