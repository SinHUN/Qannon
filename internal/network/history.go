package network

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

type ObservedNode struct {
	Label     string    `json:"label"`
	FirstSeen time.Time `json:"firstSeen"`
	LastSeen  time.Time `json:"lastSeen"`
}

type nodeHistory struct {
	path  string
	nodes []ObservedNode
}

func loadNodeHistory(directory string) (nodeHistory, error) {
	history := nodeHistory{path: filepath.Join(directory, "rpc-nodes.json")}
	data, err := os.ReadFile(history.path)
	if errors.Is(err, os.ErrNotExist) {
		return history, nil
	}
	if err != nil {
		return nodeHistory{}, err
	}
	if err := json.Unmarshal(data, &history.nodes); err != nil {
		return nodeHistory{}, err
	}
	return history, nil
}

func (h *nodeHistory) remember(label string, seen time.Time) error {
	seen = seen.UTC()
	for i := range h.nodes {
		if h.nodes[i].Label == label {
			if !seen.After(h.nodes[i].LastSeen) {
				return nil
			}
			h.nodes[i].LastSeen = seen
			return h.save()
		}
	}
	h.nodes = append(h.nodes, ObservedNode{Label: label, FirstSeen: seen, LastSeen: seen})
	return h.save()
}

func (h *nodeHistory) save() error {
	if h.path == "" {
		return nil
	}
	directory := filepath.Dir(h.path)
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(directory, ".rpc-nodes-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := json.NewEncoder(file).Encode(h.nodes); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), h.path)
}
