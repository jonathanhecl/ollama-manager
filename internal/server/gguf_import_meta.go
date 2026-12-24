package server

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// ggufImportMeta holds the minimal GGUF metadata needed to configure an
// imported model on Ollama (renderer/parser selection).
type ggufImportMeta struct {
	Architecture string
	ChatTemplate string
}

const maxGGUFMetaString = 8 << 20

func readGGUFImportMeta(path string) (ggufImportMeta, error) {
	f, err := os.Open(path)
	if err != nil {
		return ggufImportMeta{}, err
	}
	defer f.Close()

	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return ggufImportMeta{}, err
	}
	if string(magic[:]) != "GGUF" {
		return ggufImportMeta{}, errors.New("not a GGUF file")
	}
	var version uint32
	if err := binary.Read(f, binary.LittleEndian, &version); err != nil {
		return ggufImportMeta{}, err
	}
	if version < 1 || version > 3 {
		return ggufImportMeta{}, fmt.Errorf("unsupported GGUF version %d", version)
	}
	readCount := func() (uint64, error) {
		if version == 1 {
			var n uint32
			err := binary.Read(f, binary.LittleEndian, &n)
			return uint64(n), err
		}
		var n uint64
		err := binary.Read(f, binary.LittleEndian, &n)
		return n, err
	}
	if _, err := readCount(); err != nil { // tensor count
		return ggufImportMeta{}, err
	}
	kvCount, err := readCount()
	if err != nil {
		return ggufImportMeta{}, err
	}

	var meta ggufImportMeta
	for i := uint64(0); i < kvCount; i++ {
		key, err := readGGUFKey(f)
		if err != nil {
			return ggufImportMeta{}, err
		}
		var valueType uint32
		if err := binary.Read(f, binary.LittleEndian, &valueType); err != nil {
			return ggufImportMeta{}, err
		}
		keep := false
		switch key {
		case "general.architecture", "tokenizer.chat_template":
			keep = valueType == ggufTypeString
		}
		value, err := readGGUFValue(f, valueType, keep)
		if err != nil {
			return ggufImportMeta{}, err
		}
		if keep {
			s, _ := value.(string)
			if key == "general.architecture" {
				meta.Architecture = s
			} else {
				meta.ChatTemplate = s
			}
		}
		if meta.Architecture != "" && meta.ChatTemplate != "" {
			break
		}
	}
	return meta, nil
}

const (
	ggufTypeUint8   = 0
	ggufTypeInt8    = 1
	ggufTypeUint16  = 2
	ggufTypeInt16   = 3
	ggufTypeUint32  = 4
	ggufTypeInt32   = 5
	ggufTypeFloat32 = 6
	ggufTypeBool    = 7
	ggufTypeString  = 8
	ggufTypeArray   = 9
	ggufTypeUint64  = 10
	ggufTypeInt64   = 11
	ggufTypeFloat64 = 12
)

func readGGUFKey(r io.Reader) (string, error) {
	var n uint64
	if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
		return "", err
	}
	if n > 1<<20 {
		return "", errors.New("GGUF metadata key too large")
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", err
	}
	return string(buf), nil
}

func skipGGUFBytes(r io.Reader, n uint64) error {
	if n > 1<<62 {
		return errors.New("GGUF value too large")
	}
	_, err := io.CopyN(io.Discard, r, int64(n))
	return err
}

func readGGUFString(r io.Reader, keep bool) (any, error) {
	var n uint64
	if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
		return nil, err
	}
	if !keep || n > maxGGUFMetaString {
		return "", skipGGUFBytes(r, n)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return string(buf), nil
}

func readGGUFValue(r io.Reader, valueType uint32, keep bool) (any, error) {
	switch valueType {
	case ggufTypeUint8, ggufTypeInt8, ggufTypeBool:
		return nil, skipGGUFBytes(r, 1)
	case ggufTypeUint16, ggufTypeInt16:
		return nil, skipGGUFBytes(r, 2)
	case ggufTypeUint32, ggufTypeInt32, ggufTypeFloat32:
		return nil, skipGGUFBytes(r, 4)
	case ggufTypeUint64, ggufTypeInt64, ggufTypeFloat64:
		return nil, skipGGUFBytes(r, 8)
	case ggufTypeString:
		return readGGUFString(r, keep)
	case ggufTypeArray:
		var elemType uint32
		if err := binary.Read(r, binary.LittleEndian, &elemType); err != nil {
			return nil, err
		}
		var count uint64
		if err := binary.Read(r, binary.LittleEndian, &count); err != nil {
			return nil, err
		}
		if count > 1<<28 {
			return nil, errors.New("GGUF array too large")
		}
		for i := uint64(0); i < count; i++ {
			if _, err := readGGUFValue(r, elemType, false); err != nil {
				return nil, err
			}
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("unsupported GGUF value type %d", valueType)
	}
}

// hfImportRendererParser picks Ollama renderer/parser overrides for HF GGUF
// architectures that Ollama cannot auto-detect from the raw GGUF alone.
// filenames are the main model filenames and serve as a fallback when the GGUF
// metadata could not be read (e.g. a reused blob on a retried download).
func hfImportRendererParser(meta ggufImportMeta, filenames []string) (renderer, parser string) {
	arch := strings.ToLower(strings.TrimSpace(meta.Architecture))
	fromFilename := false
	if arch == "" {
		for _, name := range filenames {
			if strings.Contains(strings.ToLower(name), "glimmer") {
				arch = "glimmer"
				fromFilename = true
				break
			}
		}
	}
	if strings.Contains(arch, "glimmer") {
		if strings.Contains(meta.ChatTemplate, "reasoning_effort_map") {
			return "glimmer-1.5", "glimmer"
		}
		if fromFilename {
			for _, name := range filenames {
				lower := strings.ToLower(name)
				if strings.Contains(lower, "glimmer") &&
					(strings.Contains(lower, "1.5") || strings.Contains(lower, "1_5")) {
					return "glimmer-1.5", "glimmer"
				}
			}
		}
		return "glimmer", "glimmer"
	}
	return "", ""
}
