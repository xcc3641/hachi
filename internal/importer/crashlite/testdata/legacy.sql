-- legacy_crashlite fixture for the importer tests. Table shapes follow the real dump's \d
-- (2026-11-27 backup, only the columns the import reads); rows are made up / de-identified,
-- starting from internal/store/pg/testdata/crashlite_legacy.sql and adding what M5-1 asserts:
-- short-ID gaps (2, 12, 42 under counter 42), orphan prefix CRASHDEMO, resolved_in_next_release,
-- an orphan upload-token row, a fingerprint two issues both produce (conflict rule).
CREATE SCHEMA legacy_crashlite;
SET LOCAL search_path = legacy_crashlite, public;

CREATE TABLE projects (
    id                uuid        NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    slug              text        NOT NULL UNIQUE,
    name              text        NOT NULL,
    public_key        text        NOT NULL UNIQUE,
    passthrough_dsn   text,
    scrub_fields      text[]      NOT NULL DEFAULT '{}',
    scrub_patterns    jsonb       NOT NULL DEFAULT '[]',
    created_at        timestamptz NOT NULL DEFAULT now(),
    profiling_enabled boolean     NOT NULL DEFAULT true,
    issue_prefix      text        NOT NULL UNIQUE,
    icon_url          text
);
CREATE TABLE issue_prefixes (prefix text PRIMARY KEY);
CREATE TABLE api_tokens (
    id           uuid        NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    project_id   uuid        NOT NULL,
    name         text        NOT NULL,
    token_hash   text        NOT NULL UNIQUE,
    writable     boolean     NOT NULL DEFAULT false,
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    expires_at   timestamptz NOT NULL DEFAULT now() + '90 days'::interval
);
CREATE TABLE crashlite_upload_tokens (token_id uuid PRIMARY KEY);
CREATE TABLE issues (
    id                       uuid        NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    project_id               uuid        NOT NULL,
    fingerprint              text        NOT NULL,
    title                    text        NOT NULL,
    level                    text        NOT NULL DEFAULT 'error',
    kind                     text        NOT NULL DEFAULT 'error',
    first_seen               timestamptz NOT NULL,
    last_seen                timestamptz NOT NULL,
    event_count              bigint      NOT NULL DEFAULT 1,
    status                   text        NOT NULL DEFAULT 'open'
                                         CHECK (status IN ('open', 'resolved', 'ignored', 'regressed')),
    assignee_id              uuid,
    environment              text,
    ignore_until             timestamptz,
    ignore_count_limit       integer,
    ignore_count             integer     NOT NULL DEFAULT 0,
    first_release            text,
    regressed_at             timestamptz,
    snooze_ended_at          timestamptz,
    created_at               timestamptz NOT NULL DEFAULT now(),
    regressed_release        text,
    short_number             bigint      NOT NULL,
    resolved_in_release      text,
    resolved_in_next_release boolean     NOT NULL DEFAULT false,
    UNIQUE (project_id, short_number)
);
CREATE TABLE issue_fingerprints (
    project_id  uuid NOT NULL,
    fingerprint text NOT NULL,
    issue_id    uuid NOT NULL,
    PRIMARY KEY (project_id, fingerprint)
);
CREATE TABLE issue_counters (project_id uuid PRIMARY KEY, last_number bigint NOT NULL);
CREATE TABLE issue_history (
    id         uuid        NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    issue_id   uuid        NOT NULL,
    actor_id   uuid,
    event_type text        NOT NULL,
    details    jsonb       NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE events (
    id            uuid        NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    project_id    uuid        NOT NULL,
    event_id      text,
    "timestamp"   timestamptz NOT NULL,
    received_at   timestamptz NOT NULL DEFAULT now(),
    fingerprint   text,
    issue_id      uuid,
    level         text GENERATED ALWAYS AS (payload ->> 'level') STORED,
    environment   text GENERATED ALWAYS AS (payload ->> 'environment') STORED,
    release       text GENERATED ALWAYS AS (payload ->> 'release') STORED,
    platform      text GENERATED ALWAYS AS (payload ->> 'platform') STORED,
    trace_id      text,
    span_id       text,
    payload       jsonb       NOT NULL,
    user_identity text -- 线上是 generated（app_user_identity_field(user.id / username / email)），这里用普通列
);
CREATE TABLE releases (
    id          uuid        NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    project_id  uuid        NOT NULL,
    version     text        NOT NULL,
    deployed_at timestamptz NOT NULL DEFAULT now(),
    created_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (project_id, version)
);
CREATE TABLE crashlite_debug_files (
    project_id   uuid        NOT NULL,
    debug_id     text        NOT NULL,
    kind         text        NOT NULL CHECK (kind IN ('dart_elf', 'dsym', 'dart_symbol_map', 'proguard')),
    size         bigint      NOT NULL,
    sha1         text        NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    PRIMARY KEY (project_id, debug_id, kind)
);
CREATE TABLE crashlite_attachments (
    id              uuid        NOT NULL DEFAULT gen_random_uuid() PRIMARY KEY,
    project_id      uuid        NOT NULL,
    event_id        text        NOT NULL,
    filename        text        NOT NULL,
    content_type    text        NOT NULL DEFAULT '',
    attachment_type text        NOT NULL DEFAULT '',
    size            bigint      NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now()
);

-- 样本 ---------------------------------------------------------------------

INSERT INTO projects (id, slug, name, public_key, scrub_fields, created_at, issue_prefix, icon_url) VALUES
 ('071a55d7-1bbb-425b-92b1-e128e53da411', 'clipapp', 'Clipapp', '0123456789abcdef0123456789abcdef', '{password}', '2026-11-21 10:00+00', 'CLIPAPP', 'https://example.invalid/clipapp.png'),
 ('f5294562-4b48-40e2-97ba-a3f84d68ab05', 'yak', 'Yak', 'fedcba9876543210fedcba9876543210', '{}', '2026-11-21 11:00+00', 'YAK', NULL);
INSERT INTO issue_prefixes VALUES ('CLIPAPP'), ('YAK'), ('CRASHDEMO');

INSERT INTO api_tokens (id, project_id, name, token_hash, writable, created_at, last_used_at, expires_at) VALUES
 ('a0000000-0000-4000-8000-000000000001', '071a55d7-1bbb-425b-92b1-e128e53da411', 'clipapp sentry-cli upload', repeat('a', 64), true, '2026-11-21 10:05+00', '2026-11-26 14:41+00', '2027-11-21 10:05+00'),
 ('a0000000-0000-4000-8000-000000000002', '071a55d7-1bbb-425b-92b1-e128e53da411', 'daily triage (writable)', repeat('b', 64), true, '2026-11-23 00:00+00', '2026-11-26 00:00+00', '2027-11-23 00:00+00'),
 ('a0000000-0000-4000-8000-000000000003', 'f5294562-4b48-40e2-97ba-a3f84d68ab05', 'yak xcode-cloud upload', repeat('c', 64), true, '2026-11-21 12:00+00', '2026-11-22 02:17+00', '2027-11-21 12:00+00');
INSERT INTO crashlite_upload_tokens VALUES
 ('a0000000-0000-4000-8000-000000000001'), ('a0000000-0000-4000-8000-000000000003'),
 ('a0000000-0000-4000-8000-0000000000ff'); -- 孤儿：join 不上 api_tokens

INSERT INTO issues (id, project_id, fingerprint, title, level, kind, first_seen, last_seen, event_count, status, environment,
                    ignore_until, ignore_count_limit, ignore_count, first_release, regressed_at, created_at, regressed_release,
                    short_number, resolved_in_release, resolved_in_next_release) VALUES
 ('b0000000-0000-4000-8000-000000000001', '071a55d7-1bbb-425b-92b1-e128e53da411', repeat('1', 64), 'StateError: Bad state', 'error', 'error',
  '2026-11-22 01:40+00', '2026-11-26 16:22+00', 2, 'open', 'production', NULL, NULL, 0, 'com.acme.tide@1.4.1+22', NULL, '2026-11-22 01:40+00', NULL,
  2, NULL, false),
 ('b0000000-0000-4000-8000-000000000002', '071a55d7-1bbb-425b-92b1-e128e53da411', repeat('2', 64), 'recording_save_failed', 'fatal', 'error',
  '2026-11-23 01:00+00', '2026-11-25 01:00+00', 1, 'resolved', 'production', NULL, NULL, 0, 'com.acme.tide@1.4.1+22', NULL, '2026-11-23 01:00+00', NULL,
  12, 'com.acme.tide@1.5.0+27', false),
 ('b0000000-0000-4000-8000-000000000003', '071a55d7-1bbb-425b-92b1-e128e53da411', repeat('3', 64), 'PlatformException(…)', 'error', 'message',
  '2026-11-22 05:00+00', '2026-11-26 05:00+00', 1, 'regressed', NULL, NULL, NULL, 0, 'com.acme.tide@1.4.1+22', '2026-11-26 05:00+00', '2026-11-22 05:00+00', 'com.acme.tide@1.5.1+27',
  42, NULL, false),
 ('b0000000-0000-4000-8000-000000000004', 'f5294562-4b48-40e2-97ba-a3f84d68ab05', repeat('4', 64), 'ANR', 'error', 'error',
  '2026-11-22 03:00+00', '2026-11-22 03:00+00', 1, 'ignored', NULL, '2026-12-01 00:00+00', 0, 0, NULL, NULL, '2026-11-22 03:00+00', NULL,
  3, NULL, false);
INSERT INTO issue_fingerprints
SELECT project_id, fingerprint, id FROM issues;
INSERT INTO issue_counters VALUES
 ('071a55d7-1bbb-425b-92b1-e128e53da411', 42), ('f5294562-4b48-40e2-97ba-a3f84d68ab05', 4);
INSERT INTO issue_history (id, issue_id, actor_id, event_type, details, created_at) VALUES
 ('c0000000-0000-4000-8000-000000000001', 'b0000000-0000-4000-8000-000000000002', NULL, 'created', '{}', '2026-11-23 01:00+00'),
 ('c0000000-0000-4000-8000-000000000002', 'b0000000-0000-4000-8000-000000000002', 'd0000000-0000-4000-8000-000000000001', 'status_changed',
  '{"from": "open", "to": "resolved", "resolved_in_release": "com.acme.tide@1.5.0+27"}', '2026-11-25 02:00+00'),
 ('c0000000-0000-4000-8000-000000000003', 'b0000000-0000-4000-8000-000000000003', NULL, 'regressed',
  '{"from": "resolved", "to": "regressed", "release": "com.acme.tide@1.5.1+27"}', '2026-11-26 05:00+00');

INSERT INTO events (id, project_id, event_id, "timestamp", received_at, fingerprint, issue_id, payload, user_identity) VALUES
 ('e0000000-0000-4000-8000-000000000001', '071a55d7-1bbb-425b-92b1-e128e53da411', '0f1e2d3c4b5a69788796a5b4c3d2e1f0',
  '2026-11-22 01:40+00', '2026-11-22 01:40:02+00', repeat('1', 64), 'b0000000-0000-4000-8000-000000000001',
  '{"event_id": "0f1e2d3c4b5a69788796a5b4c3d2e1f0", "level": "error", "environment": "production", "platform": "other",
    "release": "com.acme.tide@1.4.1+22", "dist": "22",
    "user": {"id": "install-aaa", "ip_address": "203.0.113.9"},
    "tags": {"hachi.session_id": "5d6c7b8a-0000-4000-8000-000000000001"},
    "sdk": {"name": "sentry.dart.flutter", "version": "9.30.1"},
    "contexts": {"os": {"name": "iOS", "version": "18.1"}, "device": {"model": "iPhone16,1"},
                 "app": {"app_version": "1.4.1", "app_build": "22"}}}', 'install-aaa'),
 ('e0000000-0000-4000-8000-000000000002', '071a55d7-1bbb-425b-92b1-e128e53da411', 'aaaabbbbccccddddeeeeffff00001111',
  '2026-11-26 16:22+00', '2026-11-26 16:22:01+00', repeat('1', 64), 'b0000000-0000-4000-8000-000000000001',
  '{"event_id": "aaaabbbbccccddddeeeeffff00001111", "level": "error", "environment": "production", "platform": "cocoa",
    "release": "com.acme.tide@1.5.0+27",
    "user": {"id": "install-bbb", "ip_address": "{{auto}}"},
    "tags": [["hachi.session_id", "5d6c7b8a-0000-4000-8000-000000000002"], ["os", "iOS"]],
    "sdk": {"name": "sentry.cocoa.flutter", "version": "8.58.4"},
    "contexts": {"os": {"name": "iOS", "version": "17.5"}, "app": {"app_version": "1.5.0", "app_build": "27"}}}', 'install-bbb'),
 ('e0000000-0000-4000-8000-000000000003', '071a55d7-1bbb-425b-92b1-e128e53da411', 'aaaabbbbccccddddeeeeffff00002222',
  '2026-11-25 01:00+00', '2026-11-25 01:00:01+00', repeat('2', 64), 'b0000000-0000-4000-8000-000000000002',
  '{"event_id": "aaaabbbbccccddddeeeeffff00002222", "level": "fatal", "platform": "other", "fingerprint": ["recording_save_failed"],
    "user": {"id": "install-aaa"}}', 'install-aaa');

INSERT INTO releases (project_id, version, deployed_at, created_at) VALUES
 ('071a55d7-1bbb-425b-92b1-e128e53da411', 'com.acme.tide@1.4.1+22', '2026-11-21 10:10+00', '2026-11-21 10:10+00'),
 ('071a55d7-1bbb-425b-92b1-e128e53da411', 'com.acme.tide@1.5.0+27', '2026-11-24 09:00+00', '2026-11-24 08:59+00'),
 ('f5294562-4b48-40e2-97ba-a3f84d68ab05', 'com.acme.canvas@4.2.0+5', '2026-11-22 02:17+00', '2026-11-22 02:17+00');

INSERT INTO crashlite_debug_files (project_id, debug_id, kind, size, sha1, created_at, last_used_at) VALUES
 ('071a55d7-1bbb-425b-92b1-e128e53da411', 'aee3b3ce-4ef8-5745-4e46-22561ee7caf8', 'dart_elf', 35000000, repeat('d', 40), '2026-11-21 10:06+00', '2026-11-22 01:41+00'),
 ('071a55d7-1bbb-425b-92b1-e128e53da411', '0eb85352-5a3b-88e7-ef3f-c2cabd0b5fea', 'dsym', 4000000, repeat('e', 40), '2026-11-21 10:07+00', NULL);

INSERT INTO crashlite_attachments (id, project_id, event_id, filename, content_type, attachment_type, size, created_at) VALUES
 ('f0000000-0000-4000-8000-000000000001', '071a55d7-1bbb-425b-92b1-e128e53da411', '0f1e2d3c4b5a69788796a5b4c3d2e1f0', 'export_log.txt', 'text/plain', 'event.attachment', 1630, '2026-11-22 01:40:02+00'),
 ('f0000000-0000-4000-8000-000000000002', '071a55d7-1bbb-425b-92b1-e128e53da411', 'aaaabbbbccccddddeeeeffff00002222', 'export_log.txt', 'text/plain', 'event.attachment', 15972, '2026-11-25 01:00:01+00');

-- M5-1 additions ------------------------------------------------------------

-- resolved "in next release" (inventory: 0 online, the CHECK path still needs a row)
INSERT INTO issues (id, project_id, fingerprint, title, level, kind, first_seen, last_seen, event_count, status,
                    short_number, resolved_in_release, resolved_in_next_release, created_at) VALUES
 ('b0000000-0000-4000-8000-000000000005', '071a55d7-1bbb-425b-92b1-e128e53da411', repeat('5', 64), 'TypeError: null', 'error', 'error',
  '2026-11-23 06:00+00', '2026-11-23 06:00+00', 1, 'resolved', 7, 'com.acme.tide@1.5.0+27', true, '2026-11-23 06:00+00');
INSERT INTO issue_fingerprints VALUES ('071a55d7-1bbb-425b-92b1-e128e53da411', repeat('5', 64), 'b0000000-0000-4000-8000-000000000005');

-- an event of CLIPAPP-42 that groups exactly like CLIPAPP-2's events in hachi (no exception,
-- no message → fallback + level); CLIPAPP-2 was seen first and keeps the fingerprint.
INSERT INTO events (id, project_id, event_id, "timestamp", received_at, fingerprint, issue_id, payload) VALUES
 ('e0000000-0000-4000-8000-000000000004', '071a55d7-1bbb-425b-92b1-e128e53da411', 'aaaabbbbccccddddeeeeffff00003333',
  '2026-11-26 05:00+00', '2026-11-26 05:00:01+00', repeat('3', 64), 'b0000000-0000-4000-8000-000000000003',
  '{"event_id": "aaaabbbbccccddddeeeeffff00003333", "level": "error", "platform": "other", "user": {"id": "install-ccc"}}');
