package store

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"agent-cli/internal/protocol"
)

type Journal struct {
	sessionID string
	path      string
	redactor  *protocol.Redactor
	mu        sync.Mutex
	nextSeq   int
	lockFile  *os.File
}

func DefaultHome() (string, error) {
	if value := os.Getenv("XDG_STATE_HOME"); value != "" {
		return filepath.Join(value, "agent-cli"), nil
	}
	if runtime.GOOS == "darwin" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(dir, "agent-cli"), nil
	}
	if runtime.GOOS == "windows" {
		dir, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(dir, "agent-cli"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "agent-cli"), nil
}

func CreateJournal(home string, redactor *protocol.Redactor) (*Journal, error) {
	if home == "" {
		return nil, errors.New("agent-cli home is empty")
	}
	sessionsDir := filepath.Join(home, "sessions")
	if err := os.MkdirAll(sessionsDir, 0o700); err != nil {
		return nil, fmt.Errorf("create sessions directory: %w", err)
	}
	if err := os.Chmod(sessionsDir, 0o700); err != nil {
		return nil, fmt.Errorf("protect sessions directory: %w", err)
	}

	for attempt := 0; attempt < 5; attempt++ {
		sessionID, err := NewSessionID()
		if err != nil {
			return nil, err
		}
		path := filepath.Join(sessionsDir, sessionID+".jsonl")
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("create session journal: %w", err)
		}
		closeErr := file.Close()
		if closeErr != nil {
			return nil, fmt.Errorf("close new session journal: %w", closeErr)
		}
		if err := syncDirectory(sessionsDir); err != nil {
			return nil, fmt.Errorf("sync sessions directory: %w", err)
		}
		lockFile, err := lockSession(sessionLockPath(home, sessionID))
		if err != nil {
			return nil, err
		}
		return &Journal{
			sessionID: sessionID,
			path:      path,
			redactor:  redactor,
			nextSeq:   1,
			lockFile:  lockFile,
		}, nil
	}
	return nil, errors.New("could not allocate a unique session id")
}

func OpenJournal(home, sessionID string, redactor *protocol.Redactor) (*Journal, error) {
	journal, _, err := openJournalLocked(home, sessionID, redactor)
	return journal, err
}

// OpenJournalForResume 在持有会话锁后一次性读取并重放状态，避免加锁前读到的快照过期。
func OpenJournalForResume(home, sessionID string, redactor *protocol.Redactor) (*Journal, SessionState, error) {
	journal, events, err := openJournalLocked(home, sessionID, redactor)
	if err != nil {
		return nil, SessionState{}, err
	}
	state, err := Replay(events)
	if err != nil {
		_ = journal.Close()
		return nil, SessionState{}, err
	}
	return journal, state, nil
}

func openJournalLocked(home, sessionID string, redactor *protocol.Redactor) (*Journal, []protocol.Event, error) {
	if err := ValidateSessionID(sessionID); err != nil {
		return nil, nil, err
	}
	lockFile, err := lockSession(sessionLockPath(home, sessionID))
	if err != nil {
		return nil, nil, err
	}
	events, err := ReadSession(home, sessionID)
	if err != nil {
		_ = unlockSession(lockFile)
		return nil, nil, err
	}
	return &Journal{
		sessionID: sessionID,
		path:      SessionPath(home, sessionID),
		redactor:  redactor,
		nextSeq:   len(events) + 1,
		lockFile:  lockFile,
	}, events, nil
}

func (j *Journal) Close() error {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.lockFile == nil {
		return nil
	}
	lockFile := j.lockFile
	j.lockFile = nil
	return unlockSession(lockFile)
}

func (j *Journal) SessionID() string {
	return j.sessionID
}

func (j *Journal) NextSeq() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.nextSeq
}

func (j *Journal) Append(runID, kind, causationID string, payload any) (protocol.Event, error) {
	j.mu.Lock()
	defer j.mu.Unlock()

	if runID == "" {
		return protocol.Event{}, errors.New("run id is empty")
	}
	if kind == "" {
		return protocol.Event{}, errors.New("event kind is empty")
	}
	payloadJSON, err := marshalPayload(payload)
	if err != nil {
		return protocol.Event{}, fmt.Errorf("encode %s payload: %w", kind, err)
	}
	if j.redactor != nil {
		payloadJSON, err = j.redactor.JSON(payloadJSON)
		if err != nil {
			return protocol.Event{}, fmt.Errorf("sanitize %s payload: %w", kind, err)
		}
	}
	if !json.Valid(payloadJSON) {
		return protocol.Event{}, fmt.Errorf("payload for %s is not valid JSON", kind)
	}

	event := protocol.Event{
		SchemaVersion: protocol.SchemaVersion,
		SessionID:     j.sessionID,
		RunID:         runID,
		Seq:           j.nextSeq,
		Kind:          kind,
		RecordedAt:    time.Now().UTC(),
		CausationID:   causationID,
		Payload:       payloadJSON,
	}
	line, err := json.Marshal(event)
	if err != nil {
		return protocol.Event{}, fmt.Errorf("encode %s event: %w", kind, err)
	}
	line = append(line, '\n')
	if err := appendLine(j.path, line); err != nil {
		return protocol.Event{}, fmt.Errorf("persist %s event: %w", kind, err)
	}
	// 只有写入并 Sync 成功才推进序号，避免失败写入同时进入重放状态。
	j.nextSeq++
	return event, nil
}

func marshalPayload(payload any) ([]byte, error) {
	switch typed := payload.(type) {
	case json.RawMessage:
		return append([]byte(nil), typed...), nil
	case []byte:
		return append([]byte(nil), typed...), nil
	default:
		return json.Marshal(payload)
	}
}

func appendLine(path string, line []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	written, writeErr := file.Write(line)
	if writeErr == nil && written != len(line) {
		writeErr = io.ErrShortWrite
	}
	if writeErr == nil {
		writeErr = file.Sync()
	}
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func ReadSession(home, sessionID string) ([]protocol.Event, error) {
	if err := ValidateSessionID(sessionID); err != nil {
		return nil, err
	}
	file, err := os.Open(SessionPath(home, sessionID))
	if err != nil {
		return nil, fmt.Errorf("open session journal: %w", err)
	}
	defer file.Close()

	reader := bufio.NewReader(file)
	events := make([]protocol.Event, 0, 16)
	for {
		line, readErr := reader.ReadBytes('\n')
		if errors.Is(readErr, io.EOF) {
			if len(line) != 0 {
				return nil, errors.New("session journal has an incomplete trailing record")
			}
			break
		}
		if readErr != nil {
			return nil, fmt.Errorf("read session journal: %w", readErr)
		}
		if len(line) < 2 || line[len(line)-1] != '\n' {
			return nil, errors.New("session journal contains an invalid record boundary")
		}
		raw := bytes.TrimSuffix(line[:len(line)-1], []byte{'\r'})
		if len(raw) == 0 {
			return nil, errors.New("session journal contains an empty record")
		}
		event, err := decodeEvent(raw)
		if err != nil {
			return nil, fmt.Errorf("decode session record %d: %w", len(events)+1, err)
		}
		if event.SchemaVersion != protocol.SchemaVersion {
			return nil, fmt.Errorf("unsupported event schema version %d", event.SchemaVersion)
		}
		if event.SessionID != sessionID {
			return nil, errors.New("session id mismatch in journal")
		}
		if event.Seq != len(events)+1 {
			return nil, fmt.Errorf("non-contiguous event sequence at %d", event.Seq)
		}
		if event.RunID == "" || event.Kind == "" || event.RecordedAt.IsZero() {
			return nil, errors.New("session record is missing required metadata")
		}
		if len(event.Payload) == 0 || !json.Valid(event.Payload) {
			return nil, errors.New("session record payload is not valid JSON")
		}
		events = append(events, event)
	}
	if len(events) == 0 {
		return nil, errors.New("session journal is empty")
	}
	return events, nil
}

func decodeEvent(raw []byte) (protocol.Event, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var event protocol.Event
	if err := decoder.Decode(&event); err != nil {
		return protocol.Event{}, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return protocol.Event{}, errors.New("trailing JSON value")
		}
		return protocol.Event{}, err
	}
	return event, nil
}

func NewSessionID() (string, error) {
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("generate session id: %w", err)
	}
	return "sess_" + hex.EncodeToString(buffer), nil
}

func ValidateSessionID(sessionID string) error {
	if len(sessionID) < 3 || len(sessionID) > 80 {
		return errors.New("invalid session id")
	}
	for index, char := range sessionID {
		valid := (char >= 'a' && char <= 'z') ||
			(char >= 'A' && char <= 'Z') ||
			(char >= '0' && char <= '9') ||
			(char == '_') || (char == '-')
		if !valid || (index == 0 && !((char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9'))) {
			return errors.New("invalid session id")
		}
	}
	return nil
}

func SessionPath(home, sessionID string) string {
	return filepath.Join(home, "sessions", sessionID+".jsonl")
}

func sessionLockPath(home, sessionID string) string {
	return filepath.Join(home, "sessions", sessionID+".lock")
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil && runtime.GOOS != "windows" {
		return err
	}
	return nil
}
