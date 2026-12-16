# Codex

## 1. Токен

```bash
make token PRINCIPAL=codex@work SCOPES="space:work:write space:shared:read"
```

## 2. MCP-сервер

Добавь фрагмент из [`config.toml`](config.toml) в `~/.codex/config.toml` (путь абсолютный).

## 3. Инструкция агенту

Добавь [`../common/AGENTS.snippet.md`](../common/AGENTS.snippet.md) в `~/.codex/AGENTS.md`
или в `AGENTS.md` проекта.

## 4. Локальная память сессии

Собери Knowledge с помощью `make build`. В нужном Git worktree выполни команду ниже, указав абсолютный путь к бинарнику `kn`.

```sh
/path/to/knowledge/bin/kn --as codex@personal local-context codex-setup
```

Команда добавляет управляемый блок в проектный `.codex/config.toml`. Файл содержит абсолютные пути этой машины, поэтому держи его локально. Повторный запуск обновляет блок Knowledge. Сервер `knowledge_context` работает через локальный stdio, рядом с существующим сервером долговременных знаний. Он привязан к фактическому Git worktree и локальному профилю.

Открой новую сессию Codex в этом worktree и проверь определения в `/hooks`. После подтверждения `PostToolUse` сохраняет результат Bash, который передал Codex, включая вывод команд с ненулевым кодом завершения. Оригинальный результат остаётся в обычном потоке Codex. При повторной доставке одного вызова сохраняется одна запись. Размеры и фильтрация определяются политикой локального хранилища.

`SessionStart` передаёт локальный ID сессии. После возобновления и compaction он также добавляет указатель на `kn_resume`. Для поиска и чтения используй `kn_recall` и `kn_read_output` на сервере `knowledge_context`, передавая тот же аргумент `session`. Прямой просмотр доступен через `kn --as codex@personal local-context resume --session ID` из того же worktree. [Справка по локальной памяти](../../docs/local-context.md).
