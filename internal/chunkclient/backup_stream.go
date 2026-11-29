package chunkclient

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	backupFrameBytes         = 65408
	backupMetadataLimit      = 1 << 30
	backupPathBytes          = 4096
	backupMaxDescriptorBytes = 4 + backupPathBytes + 24
)

type BackupStreamInfo struct {
	Tables, Files uint32
	Bytes         uint64
}

// ReceiveBackup sends BACKUP STREAM on a connection with no outstanding
// requests. dst receives the container as it arrives. Publish it only if
// ReceiveBackup succeeds.
func (c *Client) ReceiveBackup(dst io.Writer) (info BackupStreamInfo, err error) {
	if c.conn == nil || c.broken != nil {
		return info, errors.New("BACKUP STREAM: connection is unusable")
	}
	request := Request{Statement: "BACKUP STREAM"}
	if err := c.checkRequest(request); err != nil {
		return info, err
	}
	defer func() {
		var server *ServerError
		if err != nil && !errors.As(err, &server) {
			err = fmt.Errorf("BACKUP STREAM: %w", err)
			c.RejectReply(err)
		}
	}()
	if err := c.conn.SetDeadline(time.Now().Add(c.timeout)); err != nil {
		return info, err
	}
	if err := writeRequest(c.writer, request); err != nil {
		return info, err
	}
	if err := c.writer.Flush(); err != nil {
		return info, err
	}
	line, err := readLine(c.reader)
	if err != nil {
		return info, err
	}
	if strings.HasPrefix(line, "-ERR ") {
		server := parseServerError(line[1:])
		// The server closes after this refusal because another request was buffered.
		if server.Code == "INVALID_ARGUMENT" && server.Keys["reason"] == "backup_stream_pipeline" {
			c.RejectReply(server)
		}
		return info, server
	}
	if line != "+BACKUP STREAM" {
		return info, errors.New("expected stream start")
	}
	stream := &backupFrameReader{reader: c.reader, deadline: func() error {
		return c.conn.SetReadDeadline(time.Now().Add(c.timeout))
	}}
	info, err = validateBackupStream(io.TeeReader(stream, dst))
	info.Bytes = stream.bytes
	return info, err
}

type backupFrameReader struct {
	reader   *bufio.Reader
	deadline func() error
	buffer   [backupFrameBytes + 2]byte
	payload  []byte
	bytes    uint64
	done     bool
}

func (r *backupFrameReader) Read(dst []byte) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}
	if r.done {
		return 0, io.EOF
	}
	if len(r.payload) == 0 {
		if err := r.deadline(); err != nil {
			return 0, err
		}
		header, err := r.reader.ReadSlice('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return 0, fmt.Errorf("read backup bulk header: %w", err)
		}
		line := string(header)
		if len(line) < 4 || line[0] != '$' || !strings.HasSuffix(line, "\r\n") ||
			strings.Trim(line[1:len(line)-2], "0123456789") != "" {
			return 0, errors.New("invalid backup bulk header")
		}
		length, err := strconv.ParseUint(line[1:len(line)-2], 10, 16)
		if err != nil || length > backupFrameBytes || strconv.FormatUint(length, 10) != line[1:len(line)-2] {
			return 0, errors.New("invalid backup bulk length")
		}
		frame := r.buffer[:int(length)+2]
		if _, err := io.ReadFull(r.reader, frame); err != nil {
			return 0, fmt.Errorf("read backup bulk: %w", err)
		}
		if string(frame[length:]) != "\r\n" {
			return 0, errors.New("invalid backup bulk terminator")
		}
		if length == 0 {
			r.done = true
			return 0, io.EOF
		}
		r.payload = frame[:length]
	}
	n := copy(dst, r.payload)
	r.payload = r.payload[n:]
	r.bytes += uint64(n)
	return n, nil
}

var backupTableName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func validBackupTableName(name string) bool {
	if !backupTableName.MatchString(name) {
		return false
	}
	switch name {
	case "con", "prn", "aux", "nul":
		return false
	}
	return len(name) != 4 || name[:3] != "com" && name[:3] != "lpt" || name[3] < '0' || name[3] > '9'
}

func validateBackupStream(r io.Reader) (info BackupStreamInfo, err error) {
	var header [24]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return info, fmt.Errorf("read backup container header: %w", err)
	}
	if string(header[:4]) != "CKST" || binary.LittleEndian.Uint16(header[4:]) != 1 ||
		binary.LittleEndian.Uint16(header[6:]) != 0 {
		return info, errors.New("unsupported backup container header")
	}
	digest := crc32.ChecksumIEEE(header[:])
	metadata := uint64(28) // Fixed bytes of the equivalent backup marker.
	var descriptor [backupMaxDescriptorBytes]byte
	readDescriptor := func(maxName, suffix int) (string, []byte, error) {
		if _, err := io.ReadFull(r, descriptor[:4]); err != nil {
			return "", nil, err
		}
		length := binary.LittleEndian.Uint32(descriptor[:4])
		size := uint64(length) + uint64(4+suffix)
		if length == 0 || length > uint32(maxName) || size > backupMetadataLimit-metadata {
			return "", nil, errors.New("invalid backup descriptor length or inventory size")
		}
		metadata += size
		data := descriptor[:size]
		if _, err := io.ReadFull(r, data[4:]); err != nil {
			return "", nil, err
		}
		digest = crc32.Update(digest, crc32.IEEETable, data)
		nameEnd := 4 + length
		return string(data[4:nameEnd]), data[nameEnd:], nil
	}

	info.Tables = binary.LittleEndian.Uint32(header[16:])
	info.Files = binary.LittleEndian.Uint32(header[20:])
	if uint64(info.Tables)*29+uint64(info.Files)*17 > backupMetadataLimit-metadata {
		return info, errors.New("backup inventory exceeds its size limit")
	}
	tables := make(map[string]bool)
	epochs := make(map[[16]byte]bool)
	for range info.Tables {
		name, descriptor, err := readDescriptor(64, 24)
		if err != nil {
			return info, fmt.Errorf("read backup table descriptor: %w", err)
		}
		if !validBackupTableName(name) || tables[name] {
			return info, errors.New("invalid or repeated backup table name")
		}
		epoch := [16]byte(descriptor[:16])
		if epoch == [16]byte{} || epochs[epoch] {
			return info, errors.New("invalid or repeated backup table epoch")
		}
		tables[name] = true
		epochs[epoch] = true
	}
	paths := make(map[string]bool)
	var buffer [backupFrameBytes]byte
	for range info.Files {
		name, descriptor, err := readDescriptor(backupPathBytes, 12)
		if err != nil {
			return info, fmt.Errorf("read backup file descriptor: %w", err)
		}
		if !validBackupPath(name, tables) || paths[name] {
			return info, errors.New("invalid or repeated backup inventory path")
		}
		paths[name] = true
		remaining := binary.LittleEndian.Uint64(descriptor)
		var checksum uint32
		for remaining > 0 {
			block := buffer[:min(remaining, uint64(len(buffer)))]
			if _, err := io.ReadFull(r, block); err != nil {
				return info, fmt.Errorf("read backup file: %w", err)
			}
			checksum = crc32.Update(checksum, crc32.IEEETable, block)
			remaining -= uint64(len(block))
		}
		if checksum != binary.LittleEndian.Uint32(descriptor[8:]) {
			return info, fmt.Errorf("backup file %q checksum mismatch", name)
		}
	}
	if !paths["chunkdb.manifest"] {
		return info, errors.New("backup inventory is missing its directory manifest")
	}
	for table := range tables {
		if !paths["tables/"+table+"/table.manifest"] {
			return info, fmt.Errorf("backup inventory is missing the manifest for table %q", table)
		}
	}
	var trailer [8]byte
	if _, err := io.ReadFull(r, trailer[:]); err != nil {
		return info, fmt.Errorf("read backup trailer: %w", err)
	}
	if string(trailer[:4]) != "CKBE" || binary.LittleEndian.Uint32(trailer[4:]) != digest {
		return info, errors.New("backup trailer checksum mismatch")
	}
	var extra [1]byte
	switch n, err := r.Read(extra[:]); {
	case n != 0:
		return info, errors.New("trailing bytes after backup trailer")
	case err != io.EOF:
		return info, fmt.Errorf("read backup stream terminator: %w", err)
	}
	return info, nil
}

func validBackupPath(name string, tables map[string]bool) bool {
	parts := strings.Split(name, "/")
	if len(parts) == 1 {
		switch name {
		case "chunkdb.manifest", "chunkdb.users", "chunkdb.migrations", "chunkdb.groups.owner":
			return true
		}
		return false
	}
	if len(parts) < 3 || len(parts) > 4 || parts[0] != "tables" || !tables[parts[1]] {
		return false
	}
	if len(parts) == 3 {
		switch parts[2] {
		case "table.manifest", "chunkdb.version", "chunkdb.snapshot", ".chunkdb.initialized", "chunkdb.slots", "chunkdb.index":
			return true
		}
		return false
	}
	dims := backupCoordinateDims(parts[2], "L_")
	if dims == 0 {
		return false
	}
	if parts[3] == "chunkdb.index" {
		return true
	}
	stem, ext, ok := strings.Cut(parts[3], ".")
	return ok && (ext == "chk" || ext == "wal") && backupCoordinateDims(stem, "C_") == dims
}

func backupCoordinateDims(name, prefix string) int {
	coords, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return 0
	}
	axes := strings.Split(coords, "_")
	if len(axes) != 2 && len(axes) != 3 {
		return 0
	}
	for _, axis := range axes {
		value, err := strconv.ParseInt(axis, 10, 64)
		if err != nil || strconv.FormatInt(value, 10) != axis {
			return 0
		}
	}
	return len(axes)
}
