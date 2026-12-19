# Бенчмарки Odyssey в CI

В текущем `master` `odyssey-worker` выполняет один прогон на уже запущенной Odyssey. Сборку и запуск версии под тестом выполняет CI-задача или оператор. Режим `-watch` из ранней версии описан в конце гайда.

## Как проходит прогон

```text
                    [ CI-задача ]
                          |
                          | Собирает и запускает Odyssey,
                          | затем запускает воркер
                          v
+----------------------------+              +-------------------------------+
| ВМ с воркером и Odyssey    |              | ВМ генераторов нагрузки       |
| 10.0.1.33                  |              | 10.0.1.5, 10.0.1.16, ...      |
|                            |     gRPC     |                               |
| odyssey-worker <-----------+------------->| load-generator-server :9000   |
|      |                     |              |              |                |
|      |                     |              |              v                |
|      |   Odyssey :6432 <---+--------------+---------- pgbench             |
+------+---------+-----------+              +-------------------------------+
       |         |
       |         +-- SQL ----------------> [ PostgreSQL / база нагрузки ]
       |
       +-- Метрики и метаданные --------> [ PostgreSQL / база результатов ]
```

Воркера можно запускать на ВМ с тестовой Odyssey. Воркер проверяет доступность генераторов и наличие таблиц `pgbench` через Odyssey. Затем он готовит все генераторы, запускает нагрузку параллельно, разбирает вывод и сохраняет результаты. Один генератор выполняет один прогон за раз.

| Откуда | Куда |
| --- | --- |
| Воркер | gRPC-порт каждого генератора, например `10.0.1.5:9000` |
| Воркер и все генераторы | SQL-порт Odyssey, например `10.0.1.33:6432` |
| Odyssey | PostgreSQL с базой нагрузки |
| Воркер | PostgreSQL с базой результатов, напрямую |

Ограничьте доступ к gRPC-порту адресом воркера. Генератор принимает gRPC без TLS и аутентификации. Для обеих баз можно использовать один тестовый экземпляр PostgreSQL.

## 1. Собрать бинарники

На машине сборки нужен Go 1.26.5 или новее. Для сборки Odyssey нужны Git, C-компилятор, Make, CMake 3.16+, Flex, Bison и заголовки OpenSSL. Для запуска генератора на каждом хосте нужен `pgbench` в `PATH` сервисного пользователя.

```sh
git clone https://github.com/xionter/odyssey.git "$HOME/odyssey"
ODYSSEY_SRC="$HOME/odyssey"
mkdir -p "$HOME/bin"
(
  cd "$ODYSSEY_SRC/benchmarks/worker"
  go build -o "$HOME/bin/odyssey-worker" .
  go build -o "$HOME/bin/load-generator-server" ./cmd/load-generator-server
)
"$HOME/bin/odyssey-worker" -help
"$HOME/bin/load-generator-server" -help
```

Замените URL на URL вашей копии репозитория. Скопируйте `odyssey-worker` на ВМ воркера и `load-generator-server` на каждый хост нагрузки. При сборке для другой архитектуры укажите целевые `GOOS` и `GOARCH`.

## 2. Подготовить PostgreSQL

Для готового стенда создайте базу нагрузки `test` и базу результатов `bench_results`. Выполните `pgbench -i` напрямую на бэкенде. Роли, от которой Odyssey подключается к PostgreSQL, нужны права на таблицы `pgbench`. Генератор использует встроенный сценарий `tpcb-like`.

На новой ВМ можно взять PostgreSQL и `pgbench` из пакетов или собрать их из исходников, например из ветки PostgreSQL 17. Для команды сборки ниже понадобятся C-компилятор, Make, Flex, Bison, заголовки Readline и zlib.

```sh
git clone --depth=1 --branch REL_17_STABLE https://github.com/postgres/postgres.git "$HOME/postgres"
(
  cd "$HOME/postgres"
  ./configure --prefix="$HOME/postgres/pgsql" --without-icu
  make -j"$(nproc)"
  make install
)
export PATH="$HOME/postgres/pgsql/bin:$PATH"
```

Для отдельного тестового экземпляра выполните под обычным пользователем Linux. В этом примере воркер, Odyssey и PostgreSQL работают на одной ВМ под тем же пользователем. PostgreSQL принимает подключения через Unix-сокет, а Odyssey слушает TCP.

```sh
CI_DIR="$HOME/odyssey-ci"
mkdir -p -m 700 "$CI_DIR"
mkdir -p -m 700 "$CI_DIR/locks"
initdb -D "$CI_DIR/pgdata" --auth-local=peer --auth-host=scram-sha-256
cat >> "$CI_DIR/pgdata/postgresql.conf" <<EOF

listen_addresses = ''
port = 5432
unix_socket_directories = '$CI_DIR'
EOF
pg_ctl -D "$CI_DIR/pgdata" -l "$CI_DIR/postgres.log" -w start
createdb -h "$CI_DIR" -p 5432 test
createdb -h "$CI_DIR" -p 5432 bench_results
LC_ALL=C pgbench -i -s 1 -h "$CI_DIR" -p 5432 test
```

`pgbench -i` пересоздаёт таблицы `pgbench_*`. Используйте отдельную базу нагрузки. Масштаб `-s 1` подходит для проверки стенда. Для сравнения версий фиксируйте один масштаб, набор генераторов и параметры нагрузки.

Воркер применяет схему результатов при запуске. Для отдельной базы результатов укажите её прямой DSN через `RESULTS_DATABASE_URL` и используйте роль, которая может создавать объекты в схеме и изменять ранее созданные объекты. Для экземпляра из примера DSN выглядит так.

```sh
export RESULTS_DATABASE_URL="postgresql:///bench_results?host=$CI_DIR&port=5432&sslmode=disable"
```

## 3. Собрать и запустить версию Odyssey под тестом

`TEST_REPO` должен указывать на checkout нужного коммита. Если собираете тот же checkout, что использовался для сборки воркера, задайте `TEST_REPO="$ODYSSEY_SRC"`.

```sh
TEST_REPO="$ODYSSEY_SRC"
make -C "$TEST_REPO" build_release
ODYSSEY_COMMIT="$(git -C "$TEST_REPO" rev-parse HEAD)"
```

На своём стенде используйте действующий `odyssey.conf` с маршрутом `test/rkhapov`. Для экземпляра с Unix-сокетом из предыдущего шага подойдёт такой конфиг. Для удалённых генераторов задайте частный IP ВМ с Odyssey в `ODYSSEY_HOST`. Для полностью локальной проверки замените его на `127.0.0.1`. Пример маршрута с `authentication "none"` рассчитан на изолированный тестовый стенд.

```sh
ODYSSEY_HOST=10.0.1.33
ODYSSEY_CONFIG="$CI_DIR/odyssey.conf"
cat > "$ODYSSEY_CONFIG" <<EOF
daemonize no
log_to_stdout yes
log_format "%p %t %l %m\n"
locks_dir "$CI_DIR/locks"
unix_socket_dir "$CI_DIR"
unix_socket_mode "0600"

listen {
  host "$ODYSSEY_HOST"
  port 6432
}

storage "backend" {
  type "remote"
  port 5432
}

database "test" {
  user "rkhapov" {
    authentication "none"
    storage "backend"
    storage_db "test"
    storage_user "$(id -un)"
    pool "transaction"
    pool_size 16
  }
}
EOF
```

Запустите Odyssey в отдельном терминале на ВМ и проверьте маршрут с хоста генератора.

```sh
"$HOME/odyssey/build/sources/odyssey" "$HOME/odyssey-ci/odyssey.conf"
```

В команде выше для другого checkout используйте `$TEST_REPO/build/sources/odyssey`. Для короткой ручной проверки используйте один и тот же встроенный сценарий напрямую и через Odyssey.

```sh
# На ВМ PostgreSQL, напрямую через сокет из примера.
LC_ALL=C pgbench -n -h "$CI_DIR" -p 5432 -c 4 -T 10 -P 1 test

# На генераторе, через Odyssey. Для локального стенда подставьте 127.0.0.1.
LC_ALL=C pgbench -n -h 10.0.1.33 -p 6432 -U rkhapov -c 4 -T 10 -P 1 test
```

## 4. Запустить генераторы

На каждом хосте запускайте сервер от пользователя, которому доступен `pgbench`. Используйте одну версию `pgbench` на всех хостах. `LC_ALL=C` обеспечивает английский формат вывода, который разбирает воркер. При парольной аутентификации настройте `.pgpass` или `PGPASSFILE` для пользователя генератора и отдельно для воркера, который проверяет маршрут.

```sh
# Если pgbench установлен в системном PATH, строку export можно пропустить.
export PATH="$HOME/postgres/pgsql/bin:$PATH"
pgbench --version
LC_ALL=C "$HOME/bin/load-generator-server" -address 10.0.1.5:9000
```

`-address` задаёт адрес прослушивания. На втором генераторе укажите его IP, например `10.0.1.16:9000`. Значение по умолчанию `:9000` слушает на всех интерфейсах. Для локальной проверки достаточно `127.0.0.1:9000`.

## 5. Запустить воркер

На ВМ воркера задайте `-commit-hash` по коммиту **запущенной** Odyssey. Укажите два читаемых непустых снимка конфигурации. В примере используются файлы стенда из предыдущих шагов. Воркер записывает в БД полный текст переданных файлов и их SHA-256, поэтому для конфигов с секретами передавайте снимки с удалёнными секретами. Для PostgreSQL с настройками из нескольких файлов можно сохранить вывод `pg_settings`, запросив его у **бэкенда нагрузки**.

```sh
"$HOME/bin/odyssey-worker" \
  -agents 10.0.1.5:9000,10.0.1.16:9000 \
  -host "$ODYSSEY_HOST" \
  -port 6432 \
  -db test \
  -user rkhapov \
  -clients 4 \
  -duration 60 \
  -progress 1 \
  -commit-hash "$ODYSSEY_COMMIT" \
  -environment vm1-vm2-vm3 \
  -odyssey-config "$ODYSSEY_CONFIG" \
  -postgres-config "$CI_DIR/pgdata/postgresql.conf" \
  -artifacts-dir "$CI_DIR/artifacts"
```

Для локальной проверки задайте `-agents 127.0.0.1:9000` и убедитесь, что `ODYSSEY_HOST` указывает на локальную Odyssey.

| Флаг | Назначение |
| --- | --- |
| `-agents` | Список уникальных gRPC-адресов `host:port` через запятую. Поддерживается один или несколько адресов. |
| `-host`, `-port` | Адрес Odyssey, доступный воркеру и генераторам. По умолчанию `127.0.0.1:6432`. Воркер проверяет SQL-маршрут с `sslmode=disable`. |
| `-db`, `-user` | Обязательные в gRPC-режиме клиентские имена базы и пользователя из маршрута Odyssey. |
| `-clients` | Число клиентов **на генератор**. По умолчанию 1, диапазон 1–10000. В примере два генератора запускают 8 клиентов суммарно. |
| `-duration`, `-progress` | Длительность и интервал метрик в секундах. По умолчанию 1 и 1. Длительность от 1 до 86400, интервал от 1 до длительности. Выберите интервал, который делит длительность, чтобы собрать метрики до конца прогона. |
| `-commit-hash`, `-environment` | Обязательные метаданные. Для сравнимых прогонов на одном стенде используйте одинаковый идентификатор окружения. |
| `-odyssey-config`, `-postgres-config` | Обязательные пути к снимкам конфигурации на машине воркера. |
| `-database-url` | DSN базы результатов. Если флаг опущен, воркер читает `RESULTS_DATABASE_URL`. При пустом значении используется локальный DSN `postgres://benchmarks:benchmarks@127.0.0.1:5433/benchmarks?sslmode=disable`. |
| `-artifacts-dir` | Каталог сырого вывода на машине воркера. По умолчанию `./benchmark-artifacts` относительно рабочей директории. |
| `-scenario` | Поддерживаемое значение и значение по умолчанию `pgbench`. |
| `-poll` | Интервал опроса статуса генераторов, по умолчанию `200ms`. |

Для импорта готового вывода передайте `-input <файл>` и `-started-at <RFC3339Nano>` вместо `-agents`. Объедините stdout и stderr при записи файла, чтобы сохранить итоговую сводку и строки `progress:`. Укажите фактические параметры нагрузки и те же обязательные метаданные и снимки конфигурации.

## 6. Проверить результаты

При успехе воркер пишет `saved benchmark run <UUID> on <agent>` для каждого генератора. Сырой вывод лежит в `<artifacts-dir>/<run_group_id>/<run_id>/stdout.log` и `stderr.log`. В базе `benchmark_runs` хранит запись на генератор, `benchmark_samples` — метрики по интервалам, а представление `benchmark_groups` — сводку по всей группе.

```sh
psql "$RESULTS_DATABASE_URL" -X -c '
  SELECT run_group_id, commit_hash, generators, succeeded, valid, tps, latency_avg_ms
  FROM benchmark_groups ORDER BY created_at DESC LIMIT 10'
psql "$RESULTS_DATABASE_URL" -X -c '
  SELECT run_group_id, agent_address, status, error_message
  FROM benchmark_runs ORDER BY created_at DESC LIMIT 10'
```

Успешная группа имеет `valid = true`. Если генератор недоступен или таблицы нагрузки отсутствуют, воркер завершится с ошибкой до создания строк прогона. Если прогон уже начался, ищите причину в `error_message` и сырых логах. При ошибке записи в PostgreSQL логи остаются в каталоге артефактов. Повторный запуск создаёт новую группу.

Для серий baseline и candidate запускайте скрипты из каталога `benchmarks/`.

1. Выполните `sh build.sh`. Скрипт соберёт воркер и утилиту сравнения.
2. Скопируйте `bench.conf.example` в `../bench.conf`. Для этого сценария нужен маршрут `benchmark/benchmark` на порту `6432`.
3. Запустите `sh bench.sh baseline` и `sh bench.sh candidate` с соответствующей версией Odyssey и её хешем в `ODYSSEY_COMMIT`. Каждый запуск выполнит три прогона и сохранит идентификаторы групп.
4. Выполните `sh compare.sh`. Скрипт запишет отчёт в `../results/comparison.json`.

`bench.sh` снимает `pg_settings` через `RESULTS_DATABASE_URL`. Если база нагрузки на другом экземпляре, для её снимка используйте ручной запуск из шага 5.

## Ранний режим `-watch`

Команда с `-watch` и `-agent` относится к реализации из коммита `761b14b9` (`ci v1`). Её набор флагов можно проверить командой `-help` у старого бинарника. В этом режиме монитор опрашивал вершину `-branch` в `-repository` каждые `-watch-poll`, собирал Odyssey в `-test-repo`, перезапускал её с `-odyssey-config`, затем запускал прогон на одном `-agent`. `-odyssey-pid-file` указывал на PID предыдущего процесса, `-odyssey-log` принимал stdout и stderr Odyssey, `-spool-dir` использовался для повторной отправки результатов.

В раннем режиме `-test-repo` должен быть отдельной рабочей копией. Монитор выполнял в ней `git reset --hard` и `git clean -fdx` при каждой синхронизации, поэтому конфиг, файл состояния и результаты нужно было хранить снаружи. Монитор запоминал последний коммит и его статус в `-state-file`. Флаг `-retry-failed` разрешал повтор для того же коммита после ошибки.

Собранный из текущего `master` воркер принимает `-agents` и `-artifacts-dir`. Чтобы запускать его при появлении нового коммита, настройте срабатывание своей CI-задачи на обновление ветки и выполняйте шаги сборки, запуска Odyssey и прогона в этой задаче. `-artifacts-dir` сохраняет сырые логи для диагностики, а за повторный запуск после сбоя отвечает CI-задача.
