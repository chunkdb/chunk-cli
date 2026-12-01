package backup

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
)

func Stream(client *chunkclient.Client, stdout io.Writer, path string, json bool) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".chunk-cli-backup-*")
	if err != nil {
		return fmt.Errorf("create temporary backup beside %s: %w", path, err)
	}
	defer os.Remove(file.Name())
	defer file.Close()

	info, err := client.ReceiveBackup(file)
	if err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync backup for %s: %w", path, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close backup for %s: %w", path, err)
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return fmt.Errorf("publish backup to %s: %w", path, err)
	}
	if json {
		return output.WriteJSON(stdout, output.OrderedMap{{Key: "file", Value: path}, {Key: "bytes", Value: info.Bytes}, {Key: "tables", Value: info.Tables}, {Key: "files", Value: info.Files}})
	}
	_, err = fmt.Fprintf(stdout, "wrote %d bytes to %s\n", info.Bytes, path)
	return err
}
