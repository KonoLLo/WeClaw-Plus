package messaging

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	repoIndexFileName = ".weclaw-index.json"
	repoIndexMaxFiles = 5000
	repoIndexMaxText  = 2 << 20
)

type repoIndexFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Ext  string `json:"ext"`
}

type repoIndexSymbol struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Line int    `json:"line"`
	Kind string `json:"kind"`
}

type repoIndex struct {
	Version int               `json:"version"`
	Files   []repoIndexFile   `json:"files"`
	Symbols []repoIndexSymbol `json:"symbols"`
}

var repoSymbolPatterns = []struct {
	kind string
	re   *regexp.Regexp
}{
	{"func", regexp.MustCompile(`^\s*func\s+(?:\([^)]*\)\s*)?([A-Za-z_]\w*)`)},
	{"def", regexp.MustCompile(`^\s*(?:async\s+)?def\s+([A-Za-z_]\w*)`)},
	{"class", regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?class\s+([A-Za-z_]\w*)`)},
	{"function", regexp.MustCompile(`^\s*(?:export\s+)?(?:async\s+)?function\s+([A-Za-z_]\w*)`)},
	{"fn", regexp.MustCompile(`^\s*(?:pub\s+)?fn\s+([A-Za-z_]\w*)`)},
	{"struct", regexp.MustCompile(`^\s*(?:pub\s+)?(?:struct|enum|trait)\s+([A-Za-z_]\w*)`)},
	{"type", regexp.MustCompile(`^\s*(?:export\s+)?(?:interface|type)\s+([A-Za-z_]\w*)`)},
}

func isInternalRepoFile(name string) bool {
	return name == repoIndexFileName
}

func buildRepoIndex(root string) error {
	index := repoIndex{Version: 1}
	extCounts := map[string]int{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if entry.IsDir() {
			if skipPackDir(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if isInternalRepoFile(entry.Name()) {
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || len(index.Files) >= repoIndexMaxFiles {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		ext := strings.ToLower(filepath.Ext(path))
		index.Files = append(index.Files, repoIndexFile{Path: rel, Size: info.Size(), Ext: ext})
		extCounts[ext]++
		if info.Size() <= repoIndexMaxText && looksLikeTextFile(path) {
			extractSymbols(path, rel, &index.Symbols)
		}
		return nil
	})
	if err != nil {
		return err
	}
	sort.Slice(index.Files, func(i, j int) bool { return index.Files[i].Path < index.Files[j].Path })
	sort.Slice(index.Symbols, func(i, j int) bool {
		if index.Symbols[i].Path == index.Symbols[j].Path {
			return index.Symbols[i].Line < index.Symbols[j].Line
		}
		return index.Symbols[i].Path < index.Symbols[j].Path
	})
	if len(index.Symbols) > 10000 {
		index.Symbols = index.Symbols[:10000]
	}
	data, err := json.Marshal(index)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, repoIndexFileName), data, 0o600)
}

func looksLikeTextFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	if binaryFileExts[ext] {
		return false
	}
	if textFileExts[ext] {
		return true
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	buf := make([]byte, 512)
	n, _ := file.Read(buf)
	return !strings.ContainsRune(string(buf[:n]), 0)
}

func extractSymbols(path, rel string, symbols *[]repoIndexSymbol) {
	if len(*symbols) >= 10000 {
		return
	}
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	buf := make([]byte, 64*1024)
	remainder := ""
	lineNo := 0
	for len(*symbols) < 10000 {
		n, err := file.Read(buf)
		if n == 0 {
			break
		}
		text := remainder + string(buf[:n])
		lines := strings.Split(text, "\n")
		if err == nil {
			remainder = lines[len(lines)-1]
			lines = lines[:len(lines)-1]
		} else {
			remainder = ""
		}
		for _, line := range lines {
			lineNo++
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#") {
				continue
			}
			for _, pattern := range repoSymbolPatterns {
				if match := pattern.re.FindStringSubmatch(line); len(match) == 2 {
					*symbols = append(*symbols, repoIndexSymbol{Name: match[1], Path: rel, Line: lineNo, Kind: pattern.kind})
					break
				}
			}
			if len(*symbols) >= 10000 {
				return
			}
		}
		if err != nil {
			break
		}
	}
}

func loadRepoIndex(root string) (repoIndex, bool) {
	data, err := os.ReadFile(filepath.Join(root, repoIndexFileName))
	if err != nil {
		return repoIndex{}, false
	}
	var index repoIndex
	if json.Unmarshal(data, &index) != nil || index.Version != 1 {
		return repoIndex{}, false
	}
	return index, true
}

func searchRepoIndex(root, query string, maxResults int) (string, bool) {
	index, ok := loadRepoIndex(root)
	if !ok {
		return "", false
	}
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" || len(index.Symbols) == 0 {
		return "", false
	}
	var lines []string
	for _, symbol := range index.Symbols {
		if strings.Contains(strings.ToLower(symbol.Name), query) {
			lines = append(lines, fmt.Sprintf("%s:%d:[%s] %s", symbol.Path, symbol.Line, symbol.Kind, symbol.Name))
			if len(lines) >= maxResults {
				break
			}
		}
	}
	if len(lines) == 0 {
		return "", false
	}
	return "符号索引命中：\n" + strings.Join(lines, "\n"), true
}
