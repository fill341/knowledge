# bb

Ядро ничего не знает о bb: для него bb — обычный клиент со своими токенами.

## Принцип

- У каждого профиля bb свой principal и токен:

  ```bash
  make token PRINCIPAL=bb@personal SCOPES="space:personal:write space:shared:read"
  make token PRINCIPAL=bb@work     SCOPES="space:work:write space:shared:read"
  ```

- Агентам, которых bb запускает в профиле, передаётся MCP-конфиг с **токеном этого профиля** —
  например через `kn-mcp-launch <agent> <profile>`. Тогда агент Work-профиля физически не может прочитать Personal.
- Для собственных нужд оркестрации (передать контекст между агентами, сохранить итог пайплайна) bb ходит
  в REST напрямую — через `kn` CLI или Go-клиент `pkg/kclient`:

  ```bash
  KN_PRINCIPAL=bb@work kn context --project work/billing --task "..." --format json
  KN_PRINCIPAL=bb@work kn save --project work/billing --kind note --title "Итог пайплайна" --body - --source-ref "bb:run/123" < summary.md
  ```

## Локальная память сессии Codex

Для локального провайдера Codex в BB настройте Knowledge в фактическом Git worktree треда. Для поиска и восстановления используются инструменты отдельного stdio-сервера `knowledge_context`. Профиль выбирается при установке, например `codex@personal`. Для этого сервера токен базы знаний не требуется. [Инструкция для Codex](../codex/README.md#4-локальная-память-сессии).

Подтвердите `PostToolUse` и `SessionStart` через `/hooks` в обычном Codex CLI на том же хосте, из того же worktree и с тем же `CODEX_HOME`, что использует BB. Затем откройте новую сессию через локальный провайдер Codex в этой рабочей копии. Для отдельного worktree установка и подтверждение выполняются снова, так как конфигурация содержит его абсолютный путь.

Для проверки попросите Codex выполнить безопасную команду с уникальной меткой и найти её через `kn_recall`, передав `session` из `SessionStart`. Автоматический захват Bash и чтение сохранённого результата проверены в живой сессии BB с Codex 0.177.4. Доставка указателя после compaction проверена на тестовом событии хука.

## Что осталось уточнить

Конкретная схема зависит от того, как в bb устроены профили и откуда агенты получают MCP-конфиги.
Это открытый вопрос из [docs/mvp-plan.md](../../docs/mvp-plan.md).
