package openai

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// FilePromptRepository reads prompts from <baseDir>/<name>.txt. A relative baseDir is
// resolved against the working directory (the repository root locally, /app in the
// container).
type FilePromptRepository struct {
	baseDir string
}

func NewFilePromptRepository(baseDir string) *FilePromptRepository {
	return &FilePromptRepository{baseDir: baseDir}
}

func (r *FilePromptRepository) GetPrompt(name string) (string, error) {
	filename := filepath.Join(r.baseDir, name+".txt")
	content, err := os.ReadFile(filename)
	if errors.Is(err, fs.ErrNotExist) {
		abs, _ := filepath.Abs(filename)
		return "", fmt.Errorf("prompt file not found: %s (set processor.prompt_dir or JOBSCRAPER_PROMPT_PATH)", abs)
	}
	if err != nil {
		return "", fmt.Errorf("error reading prompt file %s: %w", filename, err)
	}
	return string(content), nil
}
