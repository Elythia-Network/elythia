package drive_test

import (
	"context"
	"errors"
	"testing"

	"github.com/elythia-network/elythia/internal/core/drive"
	"github.com/elythia-network/elythia/internal/misc/id"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type md5FailFileRepo struct {
	*testutil.MockDriveFileRepository
	err error
}

func (r md5FailFileRepo) FindByMD5(string, string) (*model.DriveFile, error) { return nil, r.err }

// Upload must not store a second copy when it cannot tell whether the user
// already has the file (#4577). force skips the check altogether.
func TestUpload_DuplicateCheckDBFailure(t *testing.T) {
	dbErr := errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")
	files := testutil.NewMockDriveFileRepository()
	idGen, err := id.NewGenerator("aidx")
	require.NoError(t, err)
	svc := drive.NewService(md5FailFileRepo{files, dbErr}, testutil.NewMockDriveFolderRepository(),
		drive.NewLocalStorage(t.TempDir(), "https://example.com/files"), idGen, nil, nil, nil, nil)
	in := drive.UploadInput{User: &model.User{ID: "u1"}, Body: []byte("hello"), Name: "hello.txt"}

	_, err = svc.Upload(context.Background(), in)
	require.ErrorIs(t, err, dbErr)
	assert.Empty(t, files.Files)

	in.Force = true
	_, err = svc.Upload(context.Background(), in)
	require.NoError(t, err)
	assert.Len(t, files.Files, 1)
}
