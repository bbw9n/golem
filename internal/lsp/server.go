package lsp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"strconv"
	"strings"
	"sync"

	"github.com/bbw9n/golem/internal/db"
	golemfile "github.com/bbw9n/golem/internal/file"
	"github.com/bbw9n/golem/internal/parse"
)

const textDocumentSyncKindFull = 1

// Server is a minimal JSON-RPC 2.0 LSP server.
type Server struct {
	in     *bufio.Reader
	out    io.Writer
	logger *log.Logger

	writeMu sync.Mutex
	db      *db.DB
}

func NewServer(in io.Reader, out io.Writer, logger *log.Logger) *Server {
	return &Server{
		in:     bufio.NewReader(in),
		out:    out,
		logger: logger,
		db:     db.New(),
	}
}

func (s *Server) Run() error {
	ctx := db.WithRecorder(context.Background())
	for {
		message, err := readMessage(s.in)
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}

		var req requestMessage
		if err := json.Unmarshal(message, &req); err != nil {
			s.logger.Printf("invalid json-rpc message: %v", err)
			continue
		}

		if len(req.ID) == 0 {
			if err := s.handleNotification(ctx, req); err != nil {
				s.logger.Printf("notification %s failed: %v", req.Method, err)
			}
			continue
		}

		result, responseErr := s.handleRequest(ctx, req)
		if err := s.writeResponse(req.ID, result, responseErr); err != nil {
			return err
		}
	}
}

func (s *Server) handleRequest(ctx context.Context, req requestMessage) (any, *responseError) {
	switch req.Method {
	case "initialize":
		return initializeResult{
			Capabilities: serverCapabilities{
				TextDocumentSync:       textDocumentSyncKindFull,
				DocumentSymbolProvider: true,
			},
			ServerInfo: serverInfo{
				Name:    "golem-ls",
				Version: "0.1.0",
			},
		}, nil
	case "shutdown":
		return nil, nil
	case "textDocument/documentSymbol":
		var params documentSymbolParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, invalidParams(err)
		}
		symbols, err := s.documentSymbols(ctx, golemfile.ID(params.TextDocument.URI))
		if err != nil {
			return nil, internalError(err)
		}
		return symbols, nil
	default:
		return nil, &responseError{Code: -32601, Message: "method not found: " + req.Method}
	}
}

func (s *Server) handleNotification(_ context.Context, req requestMessage) error {
	switch req.Method {
	case "initialized", "exit":
		return nil
	case "textDocument/didOpen":
		var params didOpenTextDocumentParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return err
		}
		s.db.SetFile(
			golemfile.ID(params.TextDocument.URI),
			params.TextDocument.Version,
			[]byte(params.TextDocument.Text),
		)
	case "textDocument/didChange":
		var params didChangeTextDocumentParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return err
		}
		if len(params.ContentChanges) == 0 {
			return nil
		}
		latest := params.ContentChanges[len(params.ContentChanges)-1]
		s.db.SetFile(
			golemfile.ID(params.TextDocument.URI),
			params.TextDocument.Version,
			[]byte(latest.Text),
		)
	case "textDocument/didClose":
		var params didCloseTextDocumentParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return err
		}
		s.db.DeleteFile(golemfile.ID(params.TextDocument.URI))
	}
	return nil
}

func (s *Server) documentSymbols(ctx context.Context, id golemfile.ID) ([]documentSymbol, error) {
	key := db.QueryKey{Kind: "parse.decls", Key: string(id)}
	decls, err := db.Get(ctx, s.db, key, func(ctx context.Context) ([]parse.Decl, error) {
		snapshot, ok := s.db.File(id)
		if !ok {
			return nil, nil
		}
		return parse.Declarations(ctx, string(id), snapshot.Content)
	})
	if err != nil {
		return nil, err
	}

	symbols := make([]documentSymbol, 0, len(decls))
	for _, decl := range decls {
		kind := symbolKindVariable
		switch decl.Kind {
		case parse.DeclFunc:
			kind = symbolKindFunction
		case parse.DeclMethod:
			kind = symbolKindMethod
		case parse.DeclType:
			kind = symbolKindStruct
		case parse.DeclConst:
			kind = symbolKindConstant
		case parse.DeclVar:
			kind = symbolKindVariable
		}
		symbols = append(symbols, documentSymbol{
			Name:           decl.Name,
			Detail:         decl.Detail,
			Kind:           kind,
			Range:          fromParseRange(decl.Range),
			SelectionRange: fromParseRange(decl.SelectionRange),
		})
	}
	return symbols, nil
}

func fromParseRange(r parse.Range) lspRange {
	return lspRange{
		Start: position{Line: max(0, r.Start.Line-1), Character: max(0, r.Start.Column-1)},
		End:   position{Line: max(0, r.End.Line-1), Character: max(0, r.End.Column-1)},
	}
}

func readMessage(reader *bufio.Reader) ([]byte, error) {
	contentLength := -1
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return nil, fmt.Errorf("malformed header %q", line)
		}
		if strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil {
				return nil, fmt.Errorf("invalid Content-Length: %w", err)
			}
			contentLength = n
		}
	}
	if contentLength < 0 {
		return nil, fmt.Errorf("missing Content-Length header")
	}
	message := make([]byte, contentLength)
	if _, err := io.ReadFull(reader, message); err != nil {
		return nil, err
	}
	return message, nil
}

func (s *Server) writeResponse(id json.RawMessage, result any, responseErr *responseError) error {
	response := responseMessage{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
		Error:   responseErr,
	}
	payload, err := json.Marshal(response)
	if err != nil {
		return err
	}
	var framed bytes.Buffer
	fmt.Fprintf(&framed, "Content-Length: %d\r\n\r\n", len(payload))
	framed.Write(payload)

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err = s.out.Write(framed.Bytes())
	return err
}

func invalidParams(err error) *responseError {
	return &responseError{Code: -32602, Message: err.Error()}
}

func internalError(err error) *responseError {
	return &responseError{Code: -32603, Message: err.Error()}
}
