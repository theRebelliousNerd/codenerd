package world

import (
	"fmt"
	"io"
	"io/fs"
	"os"

	"codenerd/internal/world/codemodel"
)

func openAPIFileAdmitted(info fs.FileInfo) bool {
	return info.Mode().IsRegular() && info.Size() <= codemodel.MaxOpenAPIBytes
}

func readOpenAPIEvidence(path string, otherwise func(string) ([]byte, error)) ([]byte, error) {
	if codemodel.LanguageOf(path) != codemodel.LangOpenAPI {
		return otherwise(path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !openAPIFileAdmitted(info) {
		return nil, openAPIEvidenceLimitError()
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return nil, err
	}
	return readBoundedOpenAPI(file, info)
}

func readBoundedOpenAPI(file io.Reader, info fs.FileInfo) ([]byte, error) {
	if !openAPIFileAdmitted(info) {
		return nil, openAPIEvidenceLimitError()
	}
	source, err := io.ReadAll(io.LimitReader(file, codemodel.MaxOpenAPIBytes+1))
	if err == nil && len(source) > codemodel.MaxOpenAPIBytes {
		err = openAPIEvidenceLimitError()
	}
	return source, err
}

func openAPIEvidenceLimitError() error {
	return fmt.Errorf("OpenAPI evidence requires a regular file of at most %d bytes", codemodel.MaxOpenAPIBytes)
}
