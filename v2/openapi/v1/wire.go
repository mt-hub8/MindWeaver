package v1

type openAPIDocumentWire struct {
	OpenAPI           string              `json:"openapi"`
	Info              infoWire            `json:"info"`
	JSONSchemaDialect string              `json:"jsonSchemaDialect"`
	Servers           []serverWire        `json:"servers"`
	Paths             map[string]pathWire `json:"paths"`
	Components        componentsWire      `json:"components"`
	Auth              authWire            `json:"x-mindweaver-auth"`
	ETag              string              `json:"x-mindweaver-etag"`
}

type infoWire struct {
	Title       string `json:"title"`
	Version     string `json:"version"`
	Description string `json:"description"`
}

type serverWire struct {
	URL         string                    `json:"url"`
	Description string                    `json:"description"`
	Variables   map[string]serverVariable `json:"variables"`
}

type serverVariable struct {
	Default     string `json:"default"`
	Description string `json:"description"`
}

type authWire struct {
	BootstrapHeader       string `json:"bootstrapHeader"`
	BootstrapPath         string `json:"bootstrapPath"`
	CSRFHeader            string `json:"csrfHeader"`
	CSRFRefreshPath       string `json:"csrfRefreshPath"`
	SessionCookie         string `json:"sessionCookie"`
	SessionPersistence    string `json:"sessionPersistence"`
	SameOriginEnforcement string `json:"sameOriginEnforcement"`
}

type pathWire struct {
	Get    *operationWire `json:"get,omitempty"`
	Head   *operationWire `json:"head,omitempty"`
	Post   *operationWire `json:"post,omitempty"`
	Put    *operationWire `json:"put,omitempty"`
	Delete *operationWire `json:"delete,omitempty"`
}

type operationWire struct {
	OperationID       string                  `json:"operationId"`
	Summary           string                  `json:"summary"`
	Description       string                  `json:"description,omitempty"`
	Parameters        []parameterWire         `json:"parameters,omitempty"`
	RequestBody       *requestBodyWire        `json:"requestBody,omitempty"`
	Responses         map[string]responseWire `json:"responses"`
	Session           string                  `json:"x-mindweaver-session"`
	CSRF              string                  `json:"x-mindweaver-csrf"`
	SameOriginFetch   string                  `json:"x-mindweaver-same-origin-fetch,omitempty"`
	RetrySafety       string                  `json:"x-mindweaver-retry-safety,omitempty"`
	OptimisticControl string                  `json:"x-mindweaver-optimistic-control,omitempty"`
}

type parameterWire struct {
	Ref         string      `json:"$ref,omitempty"`
	Name        string      `json:"name,omitempty"`
	In          string      `json:"in,omitempty"`
	Description string      `json:"description,omitempty"`
	Required    bool        `json:"required,omitempty"`
	Schema      *schemaWire `json:"schema,omitempty"`
}

type requestBodyWire struct {
	Description string               `json:"description,omitempty"`
	Required    bool                 `json:"required"`
	Content     map[string]mediaWire `json:"content"`
}

type responseWire struct {
	Ref         string                `json:"$ref,omitempty"`
	Description string                `json:"description,omitempty"`
	Headers     map[string]headerWire `json:"headers,omitempty"`
	Content     map[string]mediaWire  `json:"content,omitempty"`
}

type headerWire struct {
	Description string     `json:"description"`
	Schema      schemaWire `json:"schema"`
}

type mediaWire struct {
	Schema schemaWire `json:"schema"`
}

type componentsWire struct {
	Parameters map[string]parameterWire `json:"parameters"`
	Responses  map[string]responseWire  `json:"responses"`
	Schemas    map[string]schemaWire    `json:"schemas"`
}

// schemaWire is the intentionally small JSON Schema subset used by this CORE
// document. Unknown schema vocabulary fails closed instead of being silently
// accepted by a permissive map decoder.
type schemaWire struct {
	Ref                  string                         `json:"$ref,omitempty"`
	Type                 string                         `json:"type,omitempty"`
	Format               string                         `json:"format,omitempty"`
	Description          string                         `json:"description,omitempty"`
	Properties           map[string]schemaWire          `json:"properties,omitempty"`
	Required             []string                       `json:"required,omitempty"`
	AdditionalProperties *bool                          `json:"additionalProperties,omitempty"`
	Items                *schemaWire                    `json:"items,omitempty"`
	Enum                 []string                       `json:"enum,omitempty"`
	OneOf                []schemaWire                   `json:"oneOf,omitempty"`
	Minimum              *int64                         `json:"minimum,omitempty"`
	Maximum              *int64                         `json:"maximum,omitempty"`
	MinLength            *int                           `json:"minLength,omitempty"`
	MaxLength            *int                           `json:"maxLength,omitempty"`
	Pattern              string                         `json:"pattern,omitempty"`
	MinItems             *int                           `json:"minItems,omitempty"`
	MaxItems             *int                           `json:"maxItems,omitempty"`
	StatusByCode         map[string]int                 `json:"x-mindweaver-status-by-code,omitempty"`
	RecoveryByCode       map[string]problemRecoveryWire `json:"x-mindweaver-recovery-by-code,omitempty"`
}

// Surface is the versioned allowlist for shipped CORE packages, routes,
// migrations, final SQLite tables, and executable command surfaces.
type Surface struct {
	SchemaVersion       string              `json:"schemaVersion"`
	Module              string              `json:"module"`
	ProductionDiscovery productionDiscovery `json:"productionDiscovery"`
	Packages            []string            `json:"packages"`
	Routes              []SurfaceRoute      `json:"routes"`
	Migrations          []string            `json:"migrations"`
	Tables              []string            `json:"tables"`
	Commands            []SurfaceCommand    `json:"commands"`
	ForbiddenSegments   []string            `json:"forbiddenSegments"`
}

type productionDiscovery struct {
	EvidenceOnlyMainPackages []string `json:"evidenceOnlyMainPackages"`
	ExternalModules          []string `json:"externalModules"`
	LibraryRoots             []string `json:"libraryRoots"`
	ExcludedRootPrefixes     []string `json:"excludedRootPrefixes"`
	ExcludedFileSuffixes     []string `json:"excludedFileSuffixes"`
}

// SurfaceRoute binds one real HTTP operation to its externally visible
// concurrency, idempotency, session, and Problem status behavior.
type SurfaceRoute struct {
	Method            string `json:"method"`
	Path              string `json:"path"`
	OperationID       string `json:"operationId"`
	Session           string `json:"session"`
	CSRF              string `json:"csrf"`
	IdempotencyKey    string `json:"idempotencyKey"`
	SuccessStatuses   []int  `json:"successStatuses"`
	ProblemStatuses   []int  `json:"problemStatuses"`
	TransportStatuses []int  `json:"transportStatuses"`
}

// SurfaceCommand distinguishes the user CLI from the state-free internal PDF
// protocol helper. Verbs and nested verbs are exact, not documentation hints.
type SurfaceCommand struct {
	Name                 string              `json:"name"`
	Public               bool                `json:"public"`
	SourceManifestSHA256 string              `json:"sourceManifestSHA256"`
	Packages             []string            `json:"packages"`
	ExternalModules      []string            `json:"externalModules"`
	DefaultVerb          string              `json:"defaultVerb,omitempty"`
	Verbs                []string            `json:"verbs"`
	Aliases              []string            `json:"aliases"`
	NestedVerbs          map[string][]string `json:"nestedVerbs"`
}
