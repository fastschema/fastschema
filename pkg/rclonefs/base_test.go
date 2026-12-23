package rclonefs

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"os"
	"path/filepath"
	"testing"

	"github.com/fastschema/fastschema/fs"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/stretchr/testify/assert"
)

func TestBaseRcloneDiskPut(t *testing.T) {
	ctx := context.TODO()
	tmpDir := t.TempDir()
	mockReader := bytes.NewReader([]byte("test"))
	cfgMap := configmap.New()
	cfgMap.Set("root", tmpDir)
	fsDriver, err := local.NewFs(context.Background(), "test_local_disk", tmpDir, cfgMap)
	assert.NoError(t, err)

	// Create a mock DiskBase instance
	b := &fs.DiskBase{
		DiskName: "test_local_disk",
		Root:     tmpDir,
	}

	// Create a mock BaseRcloneDisk instance
	r := &BaseRcloneDisk{
		Disk: "test_local_disk",
		Fs:   fsDriver,
		GetURL: func(path string) string {
			return "http://localhost:8080/" + path
		},
		UploadFilePath: b.UploadFilePath,
		IsAllowedMime:  b.IsAllowedMime,
	}

	// Create a mock file1
	file1 := &fs.File{
		Path:   "dir/test.txt", // relative to the root of the disk
		Name:   "test.txt",
		Reader: mockReader, // Provide a valid reader here
		Size:   uint64(mockReader.Len()),
		Type:   "text/plain",
	}

	newFile, err := r.Put(ctx, file1)
	assert.NoError(t, err)
	assert.Equal(t, "test_local_disk", newFile.Disk)
	assert.NotEmpty(t, newFile.Path)
	assert.NotEmpty(t, newFile.URL)

	// Create a mock file1
	file2 := &fs.File{
		Path:   "",
		Name:   "test.txt",
		Reader: mockReader, // Provide a valid reader here
		Size:   uint64(mockReader.Len()),
		Type:   "text/plain",
	}

	newFile2, err := r.Put(ctx, file2)
	assert.NoError(t, err)
	assert.Equal(t, "test_local_disk", newFile2.Disk)
	assert.NotEmpty(t, newFile2.Path)
}

func mockFileHeader(t *testing.T, tmpFilePath string) *multipart.FileHeader {
	var b bytes.Buffer
	w := multipart.NewWriter(&b)

	// create plain text temp file with some content
	img := image.NewRGBA(image.Rect(0, 0, 100, 100))

	// Fill the image with a color (white in this case)
	c := color.RGBA{255, 255, 255, 255}
	for y := 0; y < img.Bounds().Dy(); y++ {
		for x := 0; x < img.Bounds().Dx(); x++ {
			img.Set(x, y, c)
		}
	}

	f, err := os.Create(tmpFilePath)
	assert.NoError(t, err)
	defer f.Close()

	// Write the image to the file
	assert.NoError(t, png.Encode(f, img))

	// Open the file
	file, err := os.Open(tmpFilePath)
	assert.NoError(t, err)
	defer file.Close()

	// Create a form file
	fw, err := w.CreateFormFile("file", filepath.Base(file.Name()))
	assert.NoError(t, err)

	// Write file to the form file
	_, err = io.Copy(fw, file)
	assert.NoError(t, err)

	// Close the multipart writer so that the boundary is written
	assert.NoError(t, w.Close())

	// Create a multipart reader
	r := multipart.NewReader(&b, w.Boundary())

	// Read the multipart form
	form, err := r.ReadForm(10 << 20) // max memory 10MB
	assert.NoError(t, err)

	// Return the FileHeader of the file form-data
	return form.File["file"][0]
}

func TestBaseRcloneDiskPutMultipart(t *testing.T) {
	ctx := context.TODO()
	tmpDir := t.TempDir()
	tmpFile := tmpDir + "/test.png"
	cfgMap := configmap.New()
	cfgMap.Set("root", tmpDir)
	fsDriver, err := local.NewFs(context.Background(), "test_local_disk", tmpDir, cfgMap)
	assert.NoError(t, err)

	// Create a mock DiskBase instance
	b := &fs.DiskBase{
		DiskName: "test_local_disk",
		Root:     tmpDir,
	}

	// Create a mock BaseRcloneDisk instance
	r := &BaseRcloneDisk{
		Disk: "test_local_disk",
		Fs:   fsDriver,
		GetURL: func(path string) string {
			return "http://localhost:8080/" + path
		},
		UploadFilePath: b.UploadFilePath,
		IsAllowedMime:  b.IsAllowedMime,
	}

	newFile, err := r.PutMultipart(ctx, mockFileHeader(t, tmpFile), "dir/test.png")
	assert.NoError(t, err)
	assert.Equal(t, "test_local_disk", newFile.Disk)
	assert.NotEmpty(t, newFile.Path)
	assert.NotEmpty(t, newFile.URL)
}

func TestBaseRcloneDiskPutMultipartText(t *testing.T) {
	disk, err := NewLocal(&RcloneLocalConfig{Name: "test", Root: t.TempDir()})
	assert.NoError(t, err)

	for _, content := range []string{"", "Some notes"} {
		var b bytes.Buffer
		w := multipart.NewWriter(&b)
		part, err := w.CreateFormFile("file", "notes.txt")
		assert.NoError(t, err)
		_, err = io.WriteString(part, content)
		assert.NoError(t, err)
		assert.NoError(t, w.Close())
		form, err := multipart.NewReader(&b, w.Boundary()).ReadForm(1024)
		assert.NoError(t, err)

		file, err := disk.PutMultipart(t.Context(), form.File["file"][0])
		if assert.NoError(t, err) {
			assert.Equal(t, "text/plain; charset=utf-8", file.Type)
			assert.Equal(t, uint64(len(content)), file.Size)
		}
	}
}

func TestBaseRcloneDiskDelete(t *testing.T) {
	ctx := context.TODO()
	tmpDir := t.TempDir()
	tmpFile := tmpDir + "/test.png"
	cfgMap := configmap.New()
	cfgMap.Set("root", tmpDir)
	fsDriver, err := local.NewFs(context.Background(), "test_local_disk", tmpDir, cfgMap)
	assert.NoError(t, err)

	// Create a mock DiskBase instance
	b := &fs.DiskBase{
		DiskName: "test_local_disk",
		Root:     tmpDir,
	}

	// Create a mock BaseRcloneDisk instance
	r := &BaseRcloneDisk{
		Disk: "test_local_disk",
		Fs:   fsDriver,
		GetURL: func(path string) string {
			return "http://localhost:8080/" + path
		},
		UploadFilePath: b.UploadFilePath,
		IsAllowedMime:  b.IsAllowedMime,
	}

	newFile, err := r.PutMultipart(ctx, mockFileHeader(t, tmpFile))
	assert.NoError(t, err)
	assert.Equal(t, "test_local_disk", newFile.Disk)
	assert.NotEmpty(t, newFile.Path)
	assert.NotEmpty(t, newFile.URL)

	err = r.Delete(ctx, "/non/existing/file")
	assert.Error(t, err)

	err = r.Delete(ctx, newFile.Path)
	assert.NoError(t, err)
}
