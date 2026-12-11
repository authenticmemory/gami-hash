package engine

import (
	"encoding/csv"
	"fmt"
	"io"
	"path/filepath"
	"strings"
)

var handoverHeader = []string{"file_hash", "filename", "source_record_id"}

// HandoverPath is the CSV intended for submission. The selected output remains
// the local working manifest required by the existing resume protocol.
func HandoverPath(output string) string {
	return strings.TrimSuffix(output, filepath.Ext(output)) + "_handover.csv"
}

func writeHandover(dest destinationAccess, output string) (err error) {
	source, err := dest.OpenExisting(output, false)
	if err != nil {
		return err
	}
	defer source.Close()

	reader := csv.NewReader(skipBOM(source))
	reader.FieldsPerRecord = len(csvHeader)
	header, err := reader.Read()
	if err != nil || !sliceEqual(header, csvHeader) {
		return fmt.Errorf("working manifest has an unexpected header")
	}

	work, err := dest.CreateWork(HandoverPath(output))
	if err != nil {
		return err
	}
	defer func() {
		_ = work.Close()
		_ = dest.Remove(work.Name())
	}()
	if _, err = work.Write([]byte{0xef, 0xbb, 0xbf}); err != nil {
		return err
	}
	writer := csv.NewWriter(work)
	writer.UseCRLF = true
	if err = writer.Write(handoverHeader); err != nil {
		return err
	}
	for {
		row, readErr := reader.Read()
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
		// The working manifest's source_record_id equals relative_path. It must
		// never be copied into the submission file.
		if err = writer.Write([]string{row[2], relBase(row[0]), ""}); err != nil {
			return err
		}
	}
	writer.Flush()
	if err = writer.Error(); err != nil {
		return err
	}
	if err = work.Sync(); err != nil {
		return err
	}
	if err = work.Close(); err != nil {
		return err
	}
	return dest.Publish(work.Name(), HandoverPath(output), false)
}
