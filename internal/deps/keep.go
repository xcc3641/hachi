// Package deps pins modules that later cards will use but no code imports
// yet, so `go mod tidy` keeps them in go.mod and parallel agents do not race
// on adding them. Delete a line once real code imports that module. Nothing
// imports this package; it never lands in the binary.
package deps

import (
	_ "github.com/andybalholm/brotli"      // sentry envelope: Content-Encoding br
	_ "github.com/google/uuid"             // event ids, batch ids
	_ "github.com/klauspost/compress/zstd" // sentry envelope: zstd; fast gzip
	_ "github.com/parquet-go/parquet-go"   // jobs: Parquet export for data-lake
	_ "golang.org/x/sync/errgroup"         // fan-out with cancellation
	_ "google.golang.org/protobuf/proto"   // pug_flutter compat wire (pugcompat)
)
