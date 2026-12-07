package migrate

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #3089: 設定を読んだ後のログは logging の設定で書く。
func TestRun_LogsWithTheConfiguredFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "default.yml")
	require.NoError(t, os.WriteFile(path, []byte(`url: https://example.tld/
db: {host: db.example, port: 5432, db: misskey, user: mk, pass: secret}
logging:
  format: json
  access:
    bodies:
      request: true
`), 0o600))
	e, out, _ := testEnv(t, &fakeMigrator{}, nil)
	assert.Equal(t, 0, run(e, &bytes.Buffer{}, []string{"-config", path, "-track", "core"}))
	assert.Contains(t, out.String(), `"key":"logging.access.bodies"`)
	assert.Contains(t, out.String(), `"msg":"migration completed"`)
}
