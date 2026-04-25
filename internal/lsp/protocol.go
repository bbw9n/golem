package lsp

import "encoding/json"

type requestMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type responseMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *responseError  `json:"error,omitempty"`
}

type responseError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type initializeResult struct {
	Capabilities serverCapabilities `json:"capabilities"`
	ServerInfo   serverInfo         `json:"serverInfo"`
}

type serverCapabilities struct {
	TextDocumentSync       int  `json:"textDocumentSync"`
	DocumentSymbolProvider bool `json:"documentSymbolProvider"`
}

type serverInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type textDocumentItem struct {
	URI        string `json:"uri"`
	LanguageID string `json:"languageId"`
	Version    int32  `json:"version"`
	Text       string `json:"text"`
}

type versionedTextDocumentIdentifier struct {
	URI     string `json:"uri"`
	Version int32  `json:"version"`
}

type textDocumentIdentifier struct {
	URI string `json:"uri"`
}

type didOpenTextDocumentParams struct {
	TextDocument textDocumentItem `json:"textDocument"`
}

type didChangeTextDocumentParams struct {
	TextDocument   versionedTextDocumentIdentifier  `json:"textDocument"`
	ContentChanges []textDocumentContentChangeEvent `json:"contentChanges"`
}

type textDocumentContentChangeEvent struct {
	Text string `json:"text"`
}

type didCloseTextDocumentParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
}

type documentSymbolParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
}

type documentSymbol struct {
	Name           string           `json:"name"`
	Detail         string           `json:"detail,omitempty"`
	Kind           symbolKind       `json:"kind"`
	Range          lspRange         `json:"range"`
	SelectionRange lspRange         `json:"selectionRange"`
	Children       []documentSymbol `json:"children,omitempty"`
}

type symbolKind int

const (
	symbolKindFile        symbolKind = 1
	symbolKindModule      symbolKind = 2
	symbolKindNamespace   symbolKind = 3
	symbolKindPackage     symbolKind = 4
	symbolKindClass       symbolKind = 5
	symbolKindMethod      symbolKind = 6
	symbolKindProperty    symbolKind = 7
	symbolKindField       symbolKind = 8
	symbolKindConstructor symbolKind = 9
	symbolKindEnum        symbolKind = 10
	symbolKindInterface   symbolKind = 11
	symbolKindFunction    symbolKind = 12
	symbolKindVariable    symbolKind = 13
	symbolKindConstant    symbolKind = 14
	symbolKindString      symbolKind = 15
	symbolKindNumber      symbolKind = 16
	symbolKindBoolean     symbolKind = 17
	symbolKindArray       symbolKind = 18
	symbolKindObject      symbolKind = 19
	symbolKindKey         symbolKind = 20
	symbolKindNull        symbolKind = 21
	symbolKindEnumMember  symbolKind = 22
	symbolKindStruct      symbolKind = 23
	symbolKindEvent       symbolKind = 24
	symbolKindOperator    symbolKind = 25
	symbolKindTypeParam   symbolKind = 26
)

type lspRange struct {
	Start position `json:"start"`
	End   position `json:"end"`
}

type position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}
