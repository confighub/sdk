// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package validator

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// schemaFiles keeps downloaded schemas in a directory that any number of validators, in this
// process or others, may share. It keeps none when the directory is "".
//
// kubeconform's own cache locks only within one validator and writes a schema in place, so a
// validator can read one that another is partway through writing. Such a schema does not parse,
// which is treated like a type that has none: the resource is skipped rather than validated.
type schemaFiles struct {
	dir string
}

// file is where the schema of a type is kept for a Kubernetes version. Its location is not part
// of the name, so that a schema found at a later location is found again without asking the
// earlier ones.
func (f schemaFiles) file(kind, version, k8sVersion string) string {
	hash := sha256.Sum256([]byte(strings.Join([]string{kind, version, k8sVersion}, " ")))
	return filepath.Join(f.dir, hex.EncodeToString(hash[:])+".schema")
}

// get returns a schema and the URL it came from, which relative references in it are resolved
// against.
func (f schemaFiles) get(kind, version, k8sVersion string) (url string, schema []byte, ok bool) {
	if f.dir == "" {
		return "", nil, false
	}
	data, err := os.ReadFile(f.file(kind, version, k8sVersion))
	if err != nil {
		return "", nil, false
	}
	first, schema, ok := bytes.Cut(data, []byte("\n"))
	return string(first), schema, ok
}

// put keeps a schema, replacing the one that is there. It is given only schemas that compile: one
// that does not would stand in for those that later locations may have. One that cannot be kept
// costs a download the next time.
func (f schemaFiles) put(kind, version, k8sVersion, url string, schema []byte) {
	if f.dir == "" {
		return
	}
	data := append([]byte(url+"\n"), schema...)
	if err := writeFileAtomically(f.file(kind, version, k8sVersion), data); err != nil {
		slog.Warn("failed to cache a schema", "url", url, "error", err)
	}
}

// writeFileAtomically makes the file appear with all of its data, replacing one that is there.
func writeFileAtomically(file string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(file), "download-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), file)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}
