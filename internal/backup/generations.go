package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"golang.org/x/sync/errgroup"
)

// maxMetaBytes bounds how much of meta.json / verify.json is read. Row counts
// of a few thousand tables fit easily.
const maxMetaBytes = 16 << 20

// Generation is one generation found in the storage.
type Generation struct {
	ID string
	// Meta is nil when the generation has no meta.json (it was interrupted
	// or is still being written) or when MetaError is set.
	Meta *Meta
	// MetaError is why meta.json could not be read, such as an unknown
	// format version.
	MetaError error
	// Verify is nil until `backup verify` has written verify.json.
	Verify *VerifyResult
	// Size is the total size of the objects of the generation.
	Size    int64
	Objects []ObjectInfo
}

// Complete reports whether the generation has a readable meta.json and the
// dump it names.
//
// meta.json は最後に置くが、dump だけが消えた世代 (meta.json の Put が失敗扱いで実は
// 置けていた、手で消した、など) を戻せるものとして数えない。
func (g Generation) Complete() bool {
	if g.Meta == nil {
		return false
	}
	dump := Key(g.ID, g.Meta.DumpFile)
	for _, o := range g.Objects {
		if o.Key == dump {
			return true
		}
	}
	return false
}

// generationReadConcurrency is how many objects ListGenerations reads at once.
const generationReadConcurrency = 8

// ListGenerations returns the generations in the storage, oldest first.
func ListGenerations(ctx context.Context, st Storage) ([]Generation, error) {
	objs, err := st.List(ctx, GenerationPrefix())
	if err != nil {
		return nil, err
	}
	byID := map[string]*Generation{}
	for _, o := range objs {
		id := GenerationIDFromKey(o.Key)
		if id == "" {
			continue
		}
		g := byID[id]
		if g == nil {
			g = &Generation{ID: id}
			byID[id] = g
		}
		g.Size += o.Size
		g.Objects = append(g.Objects, o)
	}
	// 世代ごとに meta.json と verify.json を読むので、1 つずつ読むと、S3 では世代の数 × 2 回の
	// 往復を待つ (#4588)。読めなかったことは世代ごとに持ち、ほかの世代の読み取りは止めない。
	var eg errgroup.Group
	eg.SetLimit(generationReadConcurrency)
	for _, g := range byID {
		for _, o := range g.Objects {
			switch o.Key {
			case Key(g.ID, MetaFile):
				eg.Go(func() error {
					g.Meta, g.MetaError = ReadMeta(ctx, st, g.ID)
					return nil
				})
			case Key(g.ID, VerifyFile):
				eg.Go(func() error {
					// verify.json が読めなくても世代そのものは一覧に出す。
					g.Verify, _ = ReadVerify(ctx, st, g.ID)
					return nil
				})
			}
		}
	}
	_ = eg.Wait()
	out := make([]Generation, 0, len(byID))
	for _, g := range byID {
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// ReadMeta reads and decodes meta.json of generation id. It rejects format
// versions it does not know.
func ReadMeta(ctx context.Context, st Storage, id string) (*Meta, error) {
	body, err := readObject(ctx, st, id, MetaFile)
	if err != nil {
		return nil, err
	}
	return decodeMeta(id, body)
}

// decodeMeta decodes meta.json body of generation id and rejects format
// versions it does not know.
func decodeMeta(id string, body []byte) (*Meta, error) {
	var m Meta
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("backup: decode %s: %w", Key(id, MetaFile), err)
	}
	if m.FormatVersion != MetaFormatVersion {
		return nil, fmt.Errorf("backup: %s has formatVersion %d, this elythia reads %d", Key(id, MetaFile), m.FormatVersion, MetaFormatVersion)
	}
	if m.ID != id {
		return nil, fmt.Errorf("backup: %s is for generation %q", Key(id, MetaFile), m.ID)
	}
	return &m, nil
}

// ReadVerify reads verify.json of generation id.
func ReadVerify(ctx context.Context, st Storage, id string) (*VerifyResult, error) {
	var v VerifyResult
	if err := readJSON(ctx, st, id, VerifyFile, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

func readJSON(ctx context.Context, st Storage, id, name string, v any) error {
	body, err := readObject(ctx, st, id, name)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("backup: decode %s: %w", Key(id, name), err)
	}
	return nil
}
