package servercmd

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/installation"
)

// runRecovery is how pbh keeps an installation's locked keys and settings in its database: `recovery save` reads them from stdin,
// `recovery show` prints them, both as base64. It needs only the database's address, because on a new machine there is nothing else yet;
// loading the whole configuration would make new keys.
func runRecovery(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) != 1 || args[0] != "save" && args[0] != "show" {
		return errors.New("usage: paperboat-server recovery save|show")
	}
	dsn := os.Getenv("PAPERBOAT_DATABASE_DSN")
	if path := os.Getenv("PAPERBOAT_DATABASE_DSN_FILE"); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("PAPERBOAT_DATABASE_DSN_FILE: %w", err)
		}
		dsn = strings.TrimSpace(string(data))
	}
	if dsn == "" {
		return errors.New("PAPERBOAT_DATABASE_DSN is not set")
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		return err
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if args[0] == "show" {
		locked, err := installation.Recovery(ctx, store)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, base64.StdEncoding.EncodeToString(locked))
		return err
	}
	text, err := io.ReadAll(io.LimitReader(stdin, int64(base64.StdEncoding.EncodedLen(installation.MaxLockedBytes))+2))
	if err != nil {
		return err
	}
	locked, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(text)))
	if err != nil {
		return errors.New("the locked keys and settings on stdin are not base64")
	}
	return installation.SaveRecovery(ctx, store, locked)
}
