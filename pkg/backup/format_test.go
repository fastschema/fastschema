package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testInfo(tables ...string) *Info {
	info := &Info{
		Format: formatName, FormatVersion: FormatVersion, AppVersion: "1.2.3", Database: "sqlite3",
		CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Schemas:   map[string]json.RawMessage{"post": json.RawMessage(`{"name":"post"}`)},
	}
	for _, name := range tables {
		info.Tables = append(info.Tables, &Table{Name: name, Columns: []Column{{Name: "id", Type: schema.TypeInt64}}})
	}

	return info
}

func writeForTest(t *testing.T, info *Info, rows map[string][]string) []byte {
	t.Helper()
	file := &bytes.Buffer{}
	w, err := newWriter(file, testPassphrase, 10, info)
	require.NoError(t, err)
	for _, table := range info.Tables {
		require.NoError(t, w.nextTable())
		for _, row := range rows[table.Name] {
			require.NoError(t, w.addRow([]byte(row+"\n")))
		}
	}
	_, err = w.close()
	require.NoError(t, err)

	return file.Bytes()
}

func readForTest(file []byte) (map[string][]string, *Manifest, error) {
	rows := map[string][]string{}
	var info *Info
	_, manifest, err := read(bytes.NewReader(file), testPassphrase, visitor{
		info: func(i *Info) error { info = i; return nil },
		row: func(table int, line []byte) error {
			name := info.Tables[table].Name
			rows[name] = append(rows[name], string(line))
			return nil
		},
	})

	return rows, manifest, err
}

func TestWriteAndRead(t *testing.T) {
	want := map[string][]string{"second": {"[1]"}, "fourth": {}}
	for i := range 5000 {
		want["fourth"] = append(want["fourth"], fmt.Sprintf(`["%d%s"]`, i, strings.Repeat("x", 1000)))
	}
	want["fourth"] = append(want["fourth"], `["`+strings.Repeat("y", 3*partSize)+`"]`, "[2]")

	rows, manifest, err := readForTest(writeForTest(t, testInfo("first", "second", "third", "fourth", "fifth"), want))
	require.NoError(t, err)
	assert.Equal(t, want, rows)
	assert.Equal(t, int64(5003), manifest.Rows())
}

func TestReadWithoutTables(t *testing.T) {
	_, manifest, err := readForTest(writeForTest(t, testInfo(), nil))
	require.NoError(t, err)
	assert.Zero(t, manifest.Rows())
}

func TestReadKeepsErrorsOfTheVisitor(t *testing.T) {
	file := writeForTest(t, testInfo("first"), map[string][]string{"first": {"[1]"}})
	_, _, err := read(bytes.NewReader(file), testPassphrase, visitor{row: func(int, []byte) error { return io.ErrUnexpectedEOF }})
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Contains(t, err.Error(), "table first, row 1")
}

type entry struct {
	header  tar.Header
	content []byte
}

// repack changes the files of a backup and encrypts them again, as somebody can who knows
// the passphrase.
func repack(t *testing.T, file []byte, edit func(entries []entry) []entry) []byte {
	t.Helper()
	plain, err := decryptForTest(file, testPassphrase)
	require.NoError(t, err)
	unzipped, err := gzip.NewReader(bytes.NewReader(plain))
	require.NoError(t, err)
	entries, archive := []entry{}, tar.NewReader(unzipped)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		content, err := io.ReadAll(archive)
		require.NoError(t, err)
		entries = append(entries, entry{*header, content})
	}

	out := &bytes.Buffer{}
	zipped, err := gzip.NewWriterLevel(out, gzip.BestCompression) // The default of Go 1.27 is not dense enough.
	require.NoError(t, err)
	changed := tar.NewWriter(zipped)
	for _, e := range edit(entries) {
		e.header.Size = int64(len(e.content))
		require.NoError(t, changed.WriteHeader(&e.header))
		_, err := changed.Write(e.content)
		require.NoError(t, err)
	}
	require.NoError(t, changed.Close())
	require.NoError(t, zipped.Close())

	return encryptForTest(t, out.Bytes())
}

func TestReadRefusesHostileArchives(t *testing.T) {
	file := writeForTest(t, testInfo("first", "second"), map[string][]string{"first": {"[1]", "[2]"}, "second": {"[3]"}})
	_, _, err := readForTest(repack(t, file, func(entries []entry) []entry { return entries }))
	require.NoError(t, err)

	replace := func(at int, from, to string) func([]entry) []entry {
		return func(entries []entry) []entry {
			require.Contains(t, string(entries[at].content), from)
			entries[at].content = []byte(strings.Replace(string(entries[at].content), from, to, 1))
			return entries
		}
	}
	rename := func(at int, name string) func([]entry) []entry {
		return func(entries []entry) []entry { entries[at].header.Name = name; return entries }
	}
	for name, test := range map[string]struct {
		edit func([]entry) []entry
		want string
	}{
		"a changed row":      {replace(1, "[2]", "[9]"), "checksum of a table"},
		"a changed schema":   {replace(0, "post", "blog"), "checksum of backup.json"},
		"a removed row":      {replace(1, "[2]\n", ""), "checksum of a table"},
		"half a row":         {replace(2, "[3]\n", "[3]"), "the row has no end"},
		"a newer format":     {replace(0, `"format_version": 1`, `"format_version": 2`), "can only read the format 1. Use version 1.2.3"},
		"another program":    {replace(0, formatName, "other"), "not a backup of FastSchema"},
		"a table twice":      {replace(0, `"second"`, `"first"`), "is there twice"},
		"without a manifest": {func(e []entry) []entry { return e[:3] }, "damaged, incomplete"},
		"without a table":    {func(e []entry) []entry { return append(e[:2], e[3]) }, "checksum of a table"},
		"other order":        {func(e []entry) []entry { e[1], e[2] = e[2], e[1]; return e }, "instead of the file manifest.json"},
		"another file":       {rename(2, "notes.txt"), "instead of the file manifest.json"},
		"a path":             {rename(2, "../../etc/passwd"), "instead of the file manifest.json"},
		"an absolute path":   {rename(0, "/backup.json"), "instead of the file backup.json"},
		"more after it":      {nil, "more data after its end"},
		"a file after it":    {func(e []entry) []entry { return append(e, e[1]) }, "a file after its end"},
		"a link": {func(e []entry) []entry {
			e[1].header.Typeflag = tar.TypeSymlink
			e[1].header.Linkname = "x"
			e[1].content = nil
			return e
		}, "instead of the file"},
		"no files":            {func([]entry) []entry { return nil }, "damaged, incomplete"},
		"a manifest of zeros": {func(e []entry) []entry { e[3].content = make([]byte, 100); return e }, "manifest.json"},
	} {
		t.Run(name, func(t *testing.T) {
			changed := []byte{}
			if test.edit != nil {
				changed = repack(t, file, test.edit)
			} else {
				plain, err := decryptForTest(file, testPassphrase)
				require.NoError(t, err)
				more := &bytes.Buffer{}
				zipped := gzip.NewWriter(more)
				_, _ = zipped.Write(make([]byte, maxTarPadding+1))
				require.NoError(t, zipped.Close())
				changed = encryptForTest(t, append(plain, more.Bytes()...))
			}
			_, _, err := readForTest(changed)
			require.Error(t, err)
			assert.Contains(t, err.Error(), test.want)
		})
	}
}

// What the writer writes can be read, however well it is compressed and however large a row is.
func TestReadDenseContent(t *testing.T) {
	before, beforeRow := minExpansion, maxRowSize
	minExpansion, maxRowSize = 4<<20, 2<<20
	t.Cleanup(func() { minExpansion, maxRowSize = before, beforeRow })
	small, large := `["`+strings.Repeat("a", 1<<19)+`"]`, `["`+strings.Repeat("b", 9<<20)+`"]`
	rows := []string{}
	for range 100 {
		rows = append(rows, small)
	}
	want := map[string][]string{"first": append(append([]string{large}, rows...), large, "[1]"), "second": rows}
	file := writeForTest(t, testInfo("first", "second"), want)
	got, manifest, err := readForTest(file)
	require.NoError(t, err)
	assert.True(t, maps.EqualFunc(want, got, slices.Equal))
	assert.EqualValues(t, 203, manifest.Rows())
	assert.Less(t, len(file), 25<<20, "only some parts are not compressed")

	// Others can make such files, too.
	dense := repack(t, file, func(entries []entry) []entry { return entries })
	maxRowSize = beforeRow
	_, _, err = readForTest(dense)
	require.ErrorIs(t, err, errTooDense)
	minExpansion, maxRowSize = before, 2<<20
	_, _, err = readForTest(dense)
	require.ErrorContains(t, err, "the row has more than")
}

// The descriptions need much more memory than their JSON.
func TestReadDenseInfo(t *testing.T) {
	info := testInfo("first")
	info.Schemas["post"] = json.RawMessage(`"` + strings.Repeat("a", maxDenseInfo) + `"`)
	file := writeForTest(t, info, nil)
	_, _, err := readForTest(file)
	require.NoError(t, err)
	_, _, err = readForTest(repack(t, file, func(entries []entry) []entry { return entries }))
	require.ErrorContains(t, err, "backup.json is larger than the compressed file")

	small := writeForTest(t, testInfo("first"), nil)
	problems := func(list string) error {
		_, manifest, err := readForTest(repack(t, small, func(entries []entry) []entry {
			last := &entries[len(entries)-1]
			last.content = append(bytes.TrimSuffix(bytes.TrimSpace(last.content), []byte("}")), `,"problems":[`+list+`]}`...)
			return entries
		}))
		if err == nil {
			assert.Contains(t, manifest.Problems[0].String(), "(rows: 0)")
		}
		return err
	}
	require.NoError(t, problems("null"))
	require.ErrorContains(t, problems(strings.Repeat("{},", maxDenseInfo/3)+"{}"), "manifest.json is larger than the compressed file")
}

// A backup that the reader would refuse is an error at once.
func TestWriteTooManyTables(t *testing.T) {
	names := make([]string, maxTables+1)
	for i := range names {
		names[i] = fmt.Sprint(i)
	}
	_, err := newWriter(io.Discard, testPassphrase, 10, testInfo(names...))
	require.ErrorContains(t, err, "the backup has 10001 tables, the limit is 10000")
}

// zeros is a source of data that is compressed very well.
type zeros struct{ left int64 }

func (z *zeros) Read(data []byte) (int, error) {
	if z.left == 0 {
		return 0, io.EOF
	}
	n := min(int64(len(data)), z.left)
	clear(data[:n])
	z.left -= n

	return int(n), nil
}

func TestReadRefusesBombs(t *testing.T) {
	t.Run("a large backup.json", func(t *testing.T) {
		out := &bytes.Buffer{}
		zipped, _ := gzip.NewWriterLevel(out, gzip.BestSpeed)
		archive := tar.NewWriter(zipped)
		require.NoError(t, archive.WriteHeader(&tar.Header{Name: infoFile, Mode: 0600, Size: 1 << 40}))
		_, err := io.Copy(archive, &zeros{1 << 20})
		require.NoError(t, err)
		require.NoError(t, zipped.Close())
		_, _, err = readForTest(encryptForTest(t, out.Bytes()))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "the limit is")
	})

	t.Run("ratio", func(t *testing.T) {
		require.NoError(t, expansion(10, minExpansion))
		require.NoError(t, expansion(minExpansion/100, 2*minExpansion))
		require.ErrorIs(t, expansion(10, minExpansion+1), errTooDense)
		limited := &limitedReader{r: &zeros{2 * minExpansion}, compressed: &countingReader{n: 1000}}
		_, err := io.Copy(io.Discard, limited)
		require.ErrorIs(t, err, errTooDense)
		assert.Less(t, limited.n, int64(minExpansion+1<<20))
	})
}
