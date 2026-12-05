package infra

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/babarot/cf-infra/internal/importer"
	"github.com/babarot/cf-infra/internal/ui"
)

// ImportResult is what import wrote and what it could not read.
type ImportResult struct {
	Files  []importer.File
	Errors []*importer.Error
}

// Import writes manifests for the targets into dir. It writes new files
// only: if any file it would write exists, it writes nothing. A target that cannot be read is reported and the
// others are still written.
func (e *Engine) Import(ctx context.Context, dir string, targets []importer.Target) (*ImportResult, error) {
	e.Printer.Progress("Reading current state from Cloudflare API ...")
	im := &importer.Importer{Client: e.Client}
	files, errs, err := im.Build(ctx, targets)
	if err != nil {
		if ctx.Err() != nil {
			return nil, context.Canceled
		}
		return nil, errors.New(describe(err))
	}
	seen := map[string]bool{}
	for _, f := range files {
		if seen[f.Path] {
			return nil, fmt.Errorf("import would write %s twice; import the targets one at a time", f.Path)
		}
		seen[f.Path] = true
	}
	var exist []string
	for _, f := range files {
		p := filepath.Join(dir, f.Path)
		if _, err := os.Lstat(p); err == nil {
			exist = append(exist, p)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	if len(exist) > 0 {
		return nil, fmt.Errorf("import writes new files only, and these exist: %v", exist)
	}
	e.Printer.Blank()
	for _, f := range files {
		p := filepath.Join(dir, f.Path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return nil, err
		}
		// O_EXCL: a file made since the check is not overwritten.
		out, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return nil, err
		}
		_, werr := out.Write(f.Body)
		if cerr := out.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			return nil, werr
		}
		e.Printer.Progress(fmt.Sprintf("  %s %s  %s", ui.Icon(ui.IconAdd), p, ui.Dim.Render(f.Summary)))
		for _, l := range f.Left {
			e.Printer.Progress("      " + ui.Dim.Render(l))
		}
	}
	for _, x := range errs {
		e.Printer.ErrorReport(x.Target, describe(x.Err))
	}
	e.Printer.Blank()
	e.Printer.Summary(fmt.Sprintf("Wrote %s.", plural(len(files), "file")) + "\n" + ui.Dim.Render(fmt.Sprintf("Cloudflare API: %s", plural(int(e.Client.Requests()), "request"))))
	return &ImportResult{Files: files, Errors: errs}, nil
}
