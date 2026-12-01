package dirprovider

import (
	"testing"
	"path/filepath"
	"fmt"
)

func TestDebugSymlinkMixed(t *testing.T) {
	files, err := resolveFiles("testdata/symlinks")
	fmt.Printf("files: %v\nerr: %v\n", files, err)
	
	files2, err2 := resolveFiles(filepath.Join("testdata","symlinks","**","*.yaml"))
	fmt.Printf("files recursive: %v\nerr: %v\n", files2, err2)
}
