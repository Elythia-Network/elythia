package testutil

import (
	"time"

	"github.com/elythia-network/elythia/internal/misc/id"
)

// AidxGenerator returns a generator of the default id method.
func AidxGenerator() id.Generator {
	gen, err := id.NewGenerator("aidx")
	if err != nil {
		panic(err)
	}
	return gen
}

// AidxMinID returns the smallest aidx ID at t, the cursor a date becomes on a
// server of the default id method.
func AidxMinID(t time.Time) string { return AidxGenerator().MinID(t) }
