package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v4"
)

// ZoneDoc is a Zone with where it was read from.
type ZoneDoc struct {
	Zone
	Source Source
	// RecordSources holds where each of Spec.Records was written.
	RecordSources []Source
	// HasRecords says spec.records is written. A missing or null
	// spec.records leaves the zone's DNS records unmanaged; only a written
	// list, even an empty one, lets authoritative delete (ADR-001).
	HasRecords bool
}

// Source is a place in a manifest file.
type Source struct {
	File string
	Line int
}

func (s Source) String() string {
	if s.Line == 0 {
		return s.File
	}
	return fmt.Sprintf("%s:%d", s.File, s.Line)
}

// Set is every document read from the manifest paths.
type Set struct {
	Zones        []*ZoneDoc
	Policies     []*AccessPolicyDoc
	Applications []*AccessApplicationDoc
	Tunnels      []*TunnelDoc
	Buckets      []*R2BucketDoc
	Databases    []*D1DatabaseDoc
	Workers      []*WorkerDoc
}

// Len is the number of documents in the set.
func (s *Set) Len() int {
	return len(s.Zones) + len(s.Policies) + len(s.Applications) + len(s.Tunnels) + len(s.Buckets) + len(s.Databases) + len(s.Workers)
}

// Error is a problem in a manifest, with where it is.
type Error struct {
	Source  Source
	Message string
}

func (e *Error) Error() string { return e.Source.String() + ": " + e.Message }

// Errors is every problem found, in the order of the files.
type Errors []*Error

func (es Errors) Error() string {
	msgs := make([]string, len(es))
	for i, e := range es {
		msgs[i] = e.Error()
	}
	return strings.Join(msgs, "\n")
}

// Load reads the manifests at paths: files, or directories whose .yaml and
// .yml files are read recursively. It returns an Errors when any document
// cannot be read.
func Load(paths []string) (*Set, error) {
	files, err := expand(paths)
	if err != nil {
		return nil, err
	}
	set := &Set{}
	var errs Errors
	for _, f := range files {
		errs = append(errs, loadFile(set, f)...)
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return set, nil
}

func expand(paths []string) ([]string, error) {
	var files []string
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			files = append(files, p)
			continue
		}
		var found []string
		err = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && (strings.HasSuffix(path, ".yaml") || strings.HasSuffix(path, ".yml")) {
				found = append(found, path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		sort.Strings(found)
		files = append(files, found...)
	}
	return files, nil
}

type header struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
}

func loadFile(set *Set, file string) Errors {
	data, err := os.ReadFile(file)
	if err != nil {
		return Errors{{Source: Source{File: file}, Message: err.Error()}}
	}
	// Each document is read into a node tree, its kind is read, and the
	// node is then loaded into the kind's type with unknown keys rejected.
	// The node tree's Decode does not reject unknown keys.
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var errs Errors
	for {
		var n yaml.Node
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			errs = append(errs, &Error{Source: Source{File: file}, Message: cleanYAMLError(err)})
			break
		}
		if len(n.Content) == 0 {
			continue // an empty document
		}
		root := n.Content[0]
		if root.Kind == yaml.ScalarNode && root.ShortTag() == "!!null" {
			continue // an empty document after "---", as at the end of a file
		}
		src := Source{File: file, Line: root.Line}
		var h header
		if err := n.Load(&h); err != nil {
			errs = append(errs, &Error{Source: src, Message: cleanYAMLError(err)})
			continue
		}
		if h.APIVersion != APIVersion {
			errs = append(errs, &Error{Source: src, Message: fmt.Sprintf("apiVersion is %q, want %q", h.APIVersion, APIVersion)})
			continue
		}
		switch h.Kind {
		case KindZone:
			doc := &ZoneDoc{Source: src}
			if err := n.Load(&doc.Zone, yaml.WithKnownFields()); err != nil {
				errs = append(errs, &Error{Source: src, Message: cleanYAMLError(err)})
				continue
			}
			doc.RecordSources = recordSources(file, root, len(doc.Spec.RecordList()))
			doc.HasRecords = doc.Spec.Records != nil
			set.Zones = append(set.Zones, doc)
		case KindAccessPolicy:
			doc := &AccessPolicyDoc{Source: src}
			if err := n.Load(&doc.AccessPolicy, yaml.WithKnownFields()); err != nil {
				errs = append(errs, &Error{Source: src, Message: cleanYAMLError(err)})
				continue
			}
			set.Policies = append(set.Policies, doc)
		case KindAccessApplication:
			doc := &AccessApplicationDoc{Source: src}
			if err := n.Load(&doc.AccessApplication, yaml.WithKnownFields()); err != nil {
				errs = append(errs, &Error{Source: src, Message: cleanYAMLError(err)})
				continue
			}
			set.Applications = append(set.Applications, doc)
		case KindTunnel:
			doc := &TunnelDoc{Source: src}
			if err := n.Load(&doc.Tunnel, yaml.WithKnownFields()); err != nil {
				errs = append(errs, &Error{Source: src, Message: cleanYAMLError(err)})
				continue
			}
			set.Tunnels = append(set.Tunnels, doc)
		case KindR2Bucket:
			doc := &R2BucketDoc{Source: src}
			if err := n.Load(&doc.R2Bucket, yaml.WithKnownFields()); err != nil {
				errs = append(errs, &Error{Source: src, Message: cleanYAMLError(err)})
				continue
			}
			set.Buckets = append(set.Buckets, doc)
		case KindWorker:
			doc := &WorkerDoc{Source: src}
			if err := n.Load(&doc.Worker, yaml.WithKnownFields()); err != nil {
				errs = append(errs, &Error{Source: src, Message: cleanYAMLError(err)})
				continue
			}
			set.Workers = append(set.Workers, doc)
		case KindD1Database:
			doc := &D1DatabaseDoc{Source: src}
			if err := n.Load(&doc.D1Database, yaml.WithKnownFields()); err != nil {
				errs = append(errs, &Error{Source: src, Message: cleanYAMLError(err)})
				continue
			}
			set.Databases = append(set.Databases, doc)
		case "":
			errs = append(errs, &Error{Source: src, Message: "kind is missing"})
		default:
			errs = append(errs, &Error{Source: src, Message: fmt.Sprintf("kind %q is not supported", h.Kind)})
		}
	}
	return errs
}

// recordSources finds the line of each item of spec.records.
func recordSources(file string, root *yaml.Node, n int) []Source {
	out := make([]Source, n)
	for i := range out {
		out[i] = Source{File: file, Line: root.Line}
	}
	spec := mapValue(root, "spec")
	records := mapValue(spec, "records")
	if records == nil || records.Kind != yaml.SequenceNode {
		return out
	}
	for i, item := range records.Content {
		if i < n {
			out[i].Line = item.Line
		}
	}
	return out
}

func mapValue(n *yaml.Node, key string) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			v := n.Content[i+1]
			// An alias (records: *common) stands for the node it names.
			for v.Kind == yaml.AliasNode && v.Alias != nil {
				v = v.Alias
			}
			return v
		}
	}
	return nil
}

// cleanYAMLError drops the library's prefix from err.
func cleanYAMLError(err error) string {
	s := err.Error()
	s = strings.TrimPrefix(s, "yaml: ")
	s = strings.TrimPrefix(s, "construct errors: ")
	return strings.ReplaceAll(s, "\n", "; ")
}
