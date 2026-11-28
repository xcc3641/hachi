package main

import (
	"fmt"
	"strings"
)

// Storage variants of the props column compared by the load test. The
// migration-managed `events` table holds only the winner; these standalone
// tables exist only in hachi_load.
const (
	modeJSON   = "json"   // props JSON
	modeMap    = "map"    // props Map(String, String), values are raw JSON text
	modeString = "string" // props String (JSON text) + JSONExtract*
)

func propsType(mode string) string {
	switch mode {
	case modeJSON:
		return "JSON(max_dynamic_paths = 64) CODEC(ZSTD(1))"
	case modeMap:
		return "Map(String, String) CODEC(ZSTD(1))"
	case modeString:
		return "String CODEC(ZSTD(1))"
	}
	panic("bad mode " + mode)
}

func variantTable(mode string) string { return "events_" + mode }

// variantDDL mirrors migrations/0001_events.sql except for the props type.
func variantDDL(mode string) string {
	return fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s
(
    project_id    Int64,
    event_id      UUID,
    ts            DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    client_ts     DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    received_at   DateTime64(3, 'UTC') CODEC(Delta, ZSTD(1)),
    name          LowCardinality(String),
    distinct_id   String CODEC(ZSTD(1)),
    session_id    String CODEC(ZSTD(1)),
    platform      LowCardinality(String),
    os            LowCardinality(String),
    os_version    LowCardinality(String),
    app_version   LowCardinality(String),
    build         LowCardinality(String),
    device_model  LowCardinality(String),
    locale        LowCardinality(String),
    environment   LowCardinality(String),
    country       LowCardinality(String),
    tz_offset     Nullable(Int16),
    sdk           LowCardinality(String),
    props         %s,
    import_source LowCardinality(String),
    INDEX idx_distinct_id distinct_id TYPE bloom_filter(0.01) GRANULARITY 1
)
ENGINE = ReplacingMergeTree(received_at)
PARTITION BY toYYYYMM(ts)
ORDER BY (project_id, toDate(ts), name, event_id)
SETTINGS max_parts_to_merge_at_once = 10`, variantTable(mode), propsType(mode))
}

// Query fragments per mode, for the bench. key is a top-level prop name.

// propEq: string prop equals a literal.
func propEq(mode, key, val string) string {
	switch mode {
	case modeJSON:
		return fmt.Sprintf("props.%s.:String = '%s'", key, val)
	case modeMap:
		return fmt.Sprintf("props['%s'] = '\"%s\"'", key, val)
	default:
		return fmt.Sprintf("JSONExtractString(props, '%s') = '%s'", key, val)
	}
}

// propText: a prop as text for breakdowns (” when absent).
func propText(mode, key string) string {
	switch mode {
	case modeJSON:
		return fmt.Sprintf("toString(props.%s)", key)
	case modeMap:
		return fmt.Sprintf("JSONExtractString(props['%s'])", key)
	default:
		return fmt.Sprintf("JSONExtractString(props, '%s')", key)
	}
}

func insertColumns() string {
	return strings.Join([]string{"project_id", "event_id", "ts", "client_ts", "received_at", "name", "distinct_id",
		"session_id", "platform", "os", "os_version", "app_version", "build", "device_model", "locale",
		"environment", "country", "tz_offset", "sdk", "props", "import_source"}, ", ")
}
