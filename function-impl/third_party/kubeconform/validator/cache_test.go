// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package validator

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/yannh/kubeconform/pkg/resource"
)

const widget = "apiVersion: example.com/v1\nkind: %s\nmetadata:\n  name: w\nspec: {}\n"

// schemaServer serves a schema for every kind at /schemas, and nothing at /none. The schemas are
// as large as those of Kubernetes' workload types, so that writing one takes a while.
func schemaServer(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	schema := `{"type": "object", "required": ["spec"], "description": "` + strings.Repeat("x", 1<<20) + `"}`
	requests := &atomic.Int64{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if !strings.HasPrefix(r.URL.Path, "/schemas/") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(schema))
	}))
	t.Cleanup(server.Close)
	return server, requests
}

// validate checks a resource of the kind with a validator of its own, as each run of vet-schemas
// does.
func validate(t *testing.T, server *httptest.Server, cacheDir, kind string) Result {
	t.Helper()
	val, err := New([]string{
		server.URL + "/none/{{ .ResourceKind }}.json",
		server.URL + "/schemas/{{ .ResourceKind }}.json",
	}, Opts{Cache: cacheDir, Strict: true, IgnoreMissingSchemas: true})
	require.NoError(t, err)
	return val.ValidateResource(resource.Resource{Bytes: []byte(fmt.Sprintf(widget, kind))})
}

// Validators that share a cache directory must not read a schema that another is still writing:
// it does not parse, and a type with no usable schema is skipped, which passes.
func TestConcurrentValidatorsShareACache(t *testing.T) {
	server, _ := schemaServer(t)
	cacheDir := t.TempDir()
	// Validators start over the time that one takes to download and write the schema, so that some
	// look in the cache while others write to it.
	for round := range 10 {
		kind := fmt.Sprintf("Widget%d", round)
		var wg sync.WaitGroup
		results := make([]Result, 32)
		for i := range results {
			wg.Add(1)
			go func() {
				defer wg.Done()
				time.Sleep(time.Duration(i) * 200 * time.Microsecond)
				results[i] = validate(t, server, cacheDir, kind)
			}()
		}
		wg.Wait()
		for _, result := range results {
			require.NoError(t, result.Err)
			require.Equal(t, Valid, result.Status, "a validator did not get the whole schema")
		}
	}
}

func TestCachedSchemaIsNotDownloadedAgain(t *testing.T) {
	server, requests := schemaServer(t)
	cacheDir := t.TempDir()
	require.Equal(t, Valid, validate(t, server, cacheDir, "Widget").Status)
	before := requests.Load()
	require.Equal(t, Valid, validate(t, server, cacheDir, "Widget").Status)
	assert.Equal(t, before, requests.Load(), "a schema found at a later location is cached for the earlier ones too")
}

// A location that answers with something other than a usable schema must not keep the later ones
// from being asked, in the run that got the answer or in the runs after it.
func TestUnusableSchemaIsNotCached(t *testing.T) {
	for name, body := range map[string]string{
		"not JSON":           "<html>Bad gateway</html>",
		"not a valid schema": `{"type": "no-such-type"}`,
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/none/") {
					_, _ = w.Write([]byte(body))
					return
				}
				_, _ = w.Write([]byte(`{"type": "object", "required": ["spec"]}`))
			}))
			t.Cleanup(server.Close)
			cacheDir := t.TempDir()
			for range 2 {
				result := validate(t, server, cacheDir, "Widget")
				require.NoError(t, result.Err)
				assert.Equal(t, Valid, result.Status)
			}
		})
	}
}

// A cached schema that cannot be used is downloaded again, and replaced.
func TestDamagedCacheEntryIsReplaced(t *testing.T) {
	server, requests := schemaServer(t)
	cacheDir := t.TempDir()
	require.Equal(t, Valid, validate(t, server, cacheDir, "Widget").Status)
	entries, err := filepath.Glob(filepath.Join(cacheDir, "*"))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	data, err := os.ReadFile(entries[0])
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(entries[0], data[:len(data)/2], 0o600))

	assert.Equal(t, Valid, validate(t, server, cacheDir, "Widget").Status)
	before := requests.Load()
	assert.Equal(t, Valid, validate(t, server, cacheDir, "Widget").Status)
	assert.Equal(t, before, requests.Load(), "the entry was replaced")
}

// A cache that cannot be written to costs a download, not the validation.
func TestUnwritableCacheStillValidates(t *testing.T) {
	server, _ := schemaServer(t)
	cacheDir := filepath.Join(t.TempDir(), "cache")
	require.NoError(t, os.WriteFile(cacheDir, nil, 0o600))
	result := validate(t, server, cacheDir, "Widget")
	require.NoError(t, result.Err)
	assert.Equal(t, Valid, result.Status)
}
