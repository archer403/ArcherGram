# ArcherGram

Неофициальный клиент Telegram для Android в стиле iPhone / macOS.

**Основано на [Telegram для Android](https://github.com/DrKLO/Telegram)** (GNU GPL v2). ArcherGram — не официальное приложение Telegram.

## Установка и обновления

Скачайте `ArcherGram.apk` из раздела [Releases](../../releases/latest).
Приложение само проверяет новые версии здесь и предлагает обновиться
(Настройки → «Проверить обновления»).

Файлы APK здесь собраны **без ключа API**. Для входа нужен свой `api_id` / `api_hash`
с https://my.telegram.org (его нужно указать при сборке в `local.properties`:
`ARCHER_API_ID=...`, `ARCHER_API_HASH=...`).

## Что изменено

- название, иконка, пакет `com.archer.archergram`;
- оформление как на iOS: палитра, пузыри iMessage, переключатели, шрифт Inter;
- нижние вкладки: Контакты, Звонки, Чаты, Настройки;
- настройки со стрелками ›, кнопка «Новое сообщение» в шапке;
- подарки в профиле двигаются под музыку, их можно перетаскивать;
- уведомления без Firebase (через фоновое соединение);
- автообновление из GitHub Releases.

## Исходный код

ArcherGram — это Telegram для Android, версия 13.4.6
(коммит `4a0740d` в https://github.com/DrKLO/Telegram) плюс изменения из папки
[`patches/`](patches). Применить:

```
git clone https://github.com/DrKLO/Telegram.git
cd Telegram
git checkout 4a0740d
git am ../patches/*.patch
```

Лицензия: GNU GPL v2, см. [LICENSE](LICENSE). Шрифт Inter — SIL Open Font License 1.1.
