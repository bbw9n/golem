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

type notificationMessage struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type responseError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type initializeResult struct {
	Capabilities serverCapabilities `json:"capabilities"`
	ServerInfo   serverInfo         `json:"serverInfo"`
}

type initializeParams struct {
	InitializationOptions json.RawMessage   `json:"initializationOptions,omitempty"`
	RootURI               string            `json:"rootUri,omitempty"`
	WorkspaceFolders      []workspaceFolder `json:"workspaceFolders,omitempty"`
}

type serverCapabilities struct {
	TextDocumentSync        int               `json:"textDocumentSync"`
	DocumentSymbolProvider  bool              `json:"documentSymbolProvider"`
	DefinitionProvider      bool              `json:"definitionProvider"`
	ReferencesProvider      bool              `json:"referencesProvider"`
	RenameProvider          bool              `json:"renameProvider"`
	HoverProvider           bool              `json:"hoverProvider"`
	CompletionProvider      completionOptions `json:"completionProvider"`
	WorkspaceSymbolProvider bool              `json:"workspaceSymbolProvider"`
}

type completionOptions struct {
	TriggerCharacters []string `json:"triggerCharacters,omitempty"`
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

type didChangeWatchedFilesParams struct {
	Changes []fileEvent `json:"changes"`
}

type fileEvent struct {
	URI  string         `json:"uri"`
	Type fileChangeType `json:"type"`
}

type fileChangeType int

const (
	fileChangeTypeCreated fileChangeType = 1
	fileChangeTypeChanged fileChangeType = 2
	fileChangeTypeDeleted fileChangeType = 3
)

type documentSymbolParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
}

type workspaceSymbolParams struct {
	Query string `json:"query"`
}

type textDocumentPositionParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
	Position     position               `json:"position"`
}

type referenceParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
	Position     position               `json:"position"`
	Context      referenceContext       `json:"context,omitempty"`
}

type referenceContext struct {
	IncludeDeclaration bool `json:"includeDeclaration"`
}

type renameParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
	Position     position               `json:"position"`
	NewName      string                 `json:"newName"`
}

type workspaceEdit struct {
	Changes map[string][]textEdit `json:"changes,omitempty"`
}

type textEdit struct {
	Range   lspRange `json:"range"`
	NewText string   `json:"newText"`
}

type completionList struct {
	IsIncomplete bool             `json:"isIncomplete"`
	Items        []completionItem `json:"items"`
}

type completionItem struct {
	Label    string             `json:"label"`
	Kind     completionItemKind `json:"kind,omitempty"`
	Detail   string             `json:"detail,omitempty"`
	SortText string             `json:"sortText,omitempty"`
}

type completionItemKind int

const (
	completionItemKindText        completionItemKind = 1
	completionItemKindMethod      completionItemKind = 2
	completionItemKindFunction    completionItemKind = 3
	completionItemKindConstructor completionItemKind = 4
	completionItemKindField       completionItemKind = 5
	completionItemKindVariable    completionItemKind = 6
	completionItemKindClass       completionItemKind = 7
	completionItemKindInterface   completionItemKind = 8
	completionItemKindModule      completionItemKind = 9
	completionItemKindProperty    completionItemKind = 10
	completionItemKindUnit        completionItemKind = 11
	completionItemKindValue       completionItemKind = 12
	completionItemKindEnum        completionItemKind = 13
	completionItemKindKeyword     completionItemKind = 14
	completionItemKindSnippet     completionItemKind = 15
	completionItemKindColor       completionItemKind = 16
	completionItemKindFile        completionItemKind = 17
	completionItemKindReference   completionItemKind = 18
	completionItemKindFolder      completionItemKind = 19
	completionItemKindEnumMember  completionItemKind = 20
	completionItemKindConstant    completionItemKind = 21
	completionItemKindStruct      completionItemKind = 22
	completionItemKindEvent       completionItemKind = 23
	completionItemKindOperator    completionItemKind = 24
	completionItemKindTypeParam   completionItemKind = 25
)

type publishDiagnosticsParams struct {
	URI         string       `json:"uri"`
	Diagnostics []diagnostic `json:"diagnostics"`
}

type diagnostic struct {
	Range    lspRange           `json:"range"`
	Severity diagnosticSeverity `json:"severity,omitempty"`
	Source   string             `json:"source,omitempty"`
	Message  string             `json:"message"`
}

type diagnosticSeverity int

const (
	diagnosticSeverityError       diagnosticSeverity = 1
	diagnosticSeverityWarning     diagnosticSeverity = 2
	diagnosticSeverityInformation diagnosticSeverity = 3
	diagnosticSeverityHint        diagnosticSeverity = 4
)

type hover struct {
	Contents markupContent `json:"contents"`
	Range    lspRange      `json:"range,omitempty"`
}

type markupContent struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

type workspaceFolder struct {
	URI  string `json:"uri"`
	Name string `json:"name,omitempty"`
}

type location struct {
	URI   string   `json:"uri"`
	Range lspRange `json:"range"`
}

type symbolInformation struct {
	Name          string     `json:"name"`
	Kind          symbolKind `json:"kind"`
	Location      location   `json:"location"`
	ContainerName string     `json:"containerName,omitempty"`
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
