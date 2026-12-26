package train

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const (
	contractLayerDeclaration          = "declaration"
	contractLayerGeneratedConsistency = "generated-consistency"
	contractLayerSchemaSemantics      = "schema-semantics"
)

type contractCoverageEntry struct {
	File                       string
	Test                       string
	Layer                      string
	Assertions                 string
	Overlaps                   string
	CrossLayerMirroringAllowed bool
	Destination                string
}

// Cross-layer mirroring is allowed: the same expectation may be asserted in more than one layer; each occurrence stays listed with its layer and retaining destination.
var contractFixtureCoverageMatrix = []contractCoverageEntry{
	{
		File: "contract_test.go", Test: "TestContractGeneratedFiles", Layer: contractLayerGeneratedConsistency,
		Assertions:  "generates the OpenAPI fragment and MCP manifest; UPDATE=1 writes openapi/train.json and mcp/tools.json; committed and embedded openapi/train.json and committed mcp/tools.json match generation byte for byte",
		Overlaps:    "OpenAPI bytes, embedded bytes and UPDATE overlap TestContractFilesMatchGenerated and TestOpenAPIDocumentMatchesGenerated; manifest bytes and UPDATE overlap TestContractFilesMatchGenerated and TestToolsManifestMatchesGenerated; embedded document equality also appears in TestSpecTrainDeclaration",
		Destination: "WI3 merges/deletes the generation-only overlap with TestContractFilesMatchGenerated, keeping one byte-for-byte check and one UPDATE path per artifact.",
	},
	{
		File: "contract_test.go", Test: "TestContractNewOperations", Layer: contractLayerDeclaration,
		Assertions:                 "retry, accept, segment, report and sync: method, path, non-empty summary/description, description needles, public access, devflow tool export and hints, required request body presence, closed declared statuses, 200 and error media types, 400 body structure and problem type",
		Overlaps:                   "method, path, access, export, hints, statuses, 400 structure and problem type overlap TestSpecDeclaresOperationsAndAnnotations; retry/accept/report description needles overlap TestSpecOperationDescriptions; statuses/media overlap TestContractFilesOpenAPI and TestOpenAPIClosedResponseStatuses",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI2 moves unique declaration assertions (retry GitHub/rerun_failed_jobs, report SQLite/no GitHub call, sync GitHub/30 seconds, request body presence) into spec_test.go table-driven declaration tests, then removes the duplicate.",
	},
	{
		File: "contract_test.go", Test: "TestContractStatusObservedAtDescription", Layer: contractLayerDeclaration,
		Assertions:                 "train.status operation description and StatusResponse.ObservedAt tag description carry the six observed_at needles",
		Overlaps:                   "operation description needles overlap TestSpecOperationDescriptions; field description needles overlap TestSpecAcceptedAtAndObservedAtFields; OpenAPI observed_at description appears in TestOpenAPIRequestAndResponseSchemas",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI2 keeps the operation description needles in spec_test.go and the Go field description in the shared schema fixtures; remove the contract_test.go duplicate after both destinations are confirmed.",
	},
	{
		File: "contract_test.go", Test: "TestMCPToolsNewOperationInputSchemas", Layer: contractLayerSchemaSemantics,
		Assertions:                 "generated MCP manifest input schemas for retry, accept, segment, report and sync: property sets, required sets, closed root object, integer path id for retry/accept/segment, success media types, body presence, closed body object, body fields, required fields and string property types",
		Overlaps:                   "closed root object, hints, media types and output schema overlap TestToolsManifestEntries and TestMCPToolsManifestContract; committed-manifest equivalents overlap TestMCPManifestMatchesOperations; request body and query/path expectations overlap TestContractFilesOpenAPI and TestOpenAPIRequestAndResponseSchemas",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 tools_test.go schema semantics using shared operation and manifest fixtures; retain unique integer path id and added-tool body schema constraints, drop duplicates.",
	},
	{
		File: "contract_test.go", Test: "TestMCPToolsManifestContract", Layer: contractLayerSchemaSemantics,
		Assertions:                 "every exported tool matches its operation descriptor: 13 tools, unique names, removed train.events and train.watch absent, devflow servers, name/summary/description/method/path, annotations, input properties and required derived from path/query tags and request body, object output schema and success media types",
		Overlaps:                   "TestToolsManifestEntries (generated manifest), TestMCPManifestMatchesOperations (committed manifest), TestSpecDeclaresOperationsAndAnnotations (export and hints), TestContractOpenAPIDocument (OpenAPI operation presence)",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 tools_test.go schema semantics; retain one descriptor-to-manifest derivation check over shared fixtures and remove per-field duplicates.",
	},
	{
		File: "contract_test.go", Test: "TestContractUnsupportedMediaTypeResponses", Layer: contractLayerSchemaSemantics,
		Assertions:                 "operations with a request body declare 415 and those without do not; generated OpenAPI 415 presence, application/problem+json content and Problem schema; 415 declared body is ProblemDocument with empty ProblemType; at least one body operation exists",
		Overlaps:                   "OpenAPI 415 status, media type and schema reference overlap TestContractClosedErrorStatuses, TestContractErrorSchemas, TestContractFilesOpenAPI and TestOpenAPIRequestAndResponseSchemas",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 schema semantics using shared HasRequestBody, statuses and response-ref fixtures; retain the unique operation-to-OpenAPI 415 coupling and 415 binding body expectations.",
	},
	{
		File: "contract_test.go", Test: "TestContractRetryAfterHeader", Layer: contractLayerSchemaSemantics,
		Assertions:                 "every operation declares a 503 response describing stopping; only rate-limited status, submit and sync add a described Retry-After header on 503; generated OpenAPI 503 has a described string Retry-After header only for rate-limited operations",
		Overlaps:                   "TestOpenAPIRetryAfterHeader asserts the same rules against the committed document; TestContractFilesOpenAPI checks the committed 503 Retry-After subset",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 openapi_test.go schema semantics with one Retry-After test driven by the shared RateLimited fixture; remove the generated/committed duplicate.",
	},
	{
		File: "contract_test.go", Test: "TestContractClosedErrorStatuses", Layer: contractLayerSchemaSemantics,
		Assertions:                 "closed response statuses per operation in generated OpenAPI and operation declarations; 400 problem type scope; non-400 responses carry no problem type; 200 media type JSON; error media type application/problem+json; 410 only on train.claim and train.release; no event-stream responses",
		Overlaps:                   "TestOpenAPIClosedResponseStatuses duplicates the same table against the committed document; TestContractFilesOpenAPI checks committed statuses and media types; TestSpecDeclaresOperationsAndAnnotations and TestSpecErrorContractMatchesScope check declared statuses and 400 problem types",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 openapi_test.go one closed-status test using shared operation fixtures; remove generated/committed duplicate.",
	},
	{
		File: "contract_test.go", Test: "TestContractOpenAPIDocument", Layer: contractLayerSchemaSemantics,
		Assertions:                 "generated OpenAPI unique operationIds and 13-operation count; every operation present; every operation 200 JSON and x-speed-mcp; no old event/watch paths or event-stream responses; 410 only on train.claim and train.release; requestBody required exactly for request-body operations; 37 component schema names; selected component property sets; SegmentResponse conditional fields",
		Overlaps:                   "TestOpenAPIDocumentStructure (committed operation IDs, method/path, x-speed-mcp, Problem), TestContractFilesOpenAPI (committed operations, statuses, media, request bodies, components and fields), TestContractErrorSchemas (refs), TestOpenAPIRequestAndResponseSchemas (component fields)",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 openapi_test.go schema semantics with shared fixtures; retain generated-document coverage once and drop duplicate generated/committed field lists.",
	},
	{
		File: "contract_test.go", Test: "TestContractErrorSchemas", Layer: contractLayerSchemaSemantics,
		Assertions:                 "error component schemas carry base and extension properties; required type and status; extension properties optional; per-operation and per-status response schema references",
		Overlaps:                   "TestOpenAPIErrorSchemasCarryExtensions (committed error properties and optional extensions), TestContractFilesOpenAPI (error bodies and response refs), TestOpenAPIRequestAndResponseSchemas (response refs), TestSpecErrorBodyFields (Go struct error bodies)",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 openapi_test.go schema semantics using shared error-body and ResponseRefs fixtures; retain one response-ref table.",
	},
	{
		File: "contract_files_test.go", Test: "TestContractFilesMatchGenerated", Layer: contractLayerGeneratedConsistency,
		Assertions:  "repeated OpenAPI and manifest generation stable; contractFileSync checks or writes openapi/train.json and mcp/tools.json; embedded openapi/train.json matches generated bytes",
		Overlaps:    "stability overlaps TestOpenAPIGenerationIsStable and TestToolsGenerationIsStable; OpenAPI bytes/embedded overlap TestContractGeneratedFiles and TestOpenAPIDocumentMatchesGenerated; manifest bytes overlap TestContractGeneratedFiles and TestToolsManifestMatchesGenerated; UPDATE path overlaps all three",
		Destination: "WI3 consolidates generation-only overlap with TestContractGeneratedFiles; retain one byte-for-byte check and UPDATE path per artifact with stability and embedded checks covered once.",
	},
	{
		File: "contract_files_test.go", Test: "TestContractFilesUpdateBehavior", Layer: contractLayerGeneratedConsistency,
		Assertions:  "contractFileSync missing-file read error; update writes and reads back; read-only clean compare; stale content error; read-only leaves file unchanged; repeated update stable",
		Destination: "WI3 retains this unique helper behavior with the shared file-sync helper.",
	},
	{
		File: "contract_files_test.go", Test: "TestContractFilesOpenAPI", Layer: contractLayerSchemaSemantics,
		Assertions:                 "committed train.json openapi and info version/title; unique operation IDs, 13-operation count, method and path; closed statuses; non-empty response descriptions; 200 media types and schema refs; error media types and refs; Retry-After; every operation carries x-speed-mcp; seven request body schemas; submit mode enum; 37 components; Problem fields, required and primitive types; component field sets including SegmentResponse conditional fields; SegmentStatus blocked_by/state enums; SegmentResponse state enum; ResourceStatus nullable max and optional fields; three error bodies; no public cursor properties; all refs resolve and Problem is referenced",
		Overlaps:                   "TestOpenAPIDocumentStructure, TestOpenAPIClosedResponseStatuses, TestContractClosedErrorStatuses, TestOpenAPIRetryAfterHeader, TestContractRetryAfterHeader, TestContractOpenAPIDocument, TestOpenAPIRequestAndResponseSchemas, TestOpenAPIErrorSchemasCarryExtensions, TestContractErrorSchemas, TestOpenAPIResourceStatusHostedLimitNullability",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 handles remaining schema semantics in contract_files_test.go using shared fixtures; retain unique non-empty response descriptions, request property types, submit mode enum, SegmentStatus enums, all-refs-resolve and Problem-referenced checks; drop duplicates.",
	},
	{
		File: "contract_files_test.go", Test: "TestMCPManifestMatchesOperations", Layer: contractLayerSchemaSemantics,
		Assertions:                 "committed mcp/tools.json count equals exported operations; 13 tool entries with method, path, hints, input properties/required and required output fields; no duplicate tool; removed train.events, train.watch and train.event absent; no public cursor properties; descriptor servers, title and description; object output schema",
		Overlaps:                   "TestToolsManifestEntries (generated manifest subset including order), TestMCPToolsManifestContract (descriptor-derived generated manifest), TestMCPToolsNewOperationInputSchemas, TestToolsInputSchemas (input subset), TestToolsGeneratedSchemasAcceptContractValues (output schema semantics)",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 handles remaining schema semantics in contract_files_test.go using shared manifest and schema fixtures; retain committed-manifest output required-field check once and drop generated duplicates.",
	},
	{
		File: "openapi_test.go", Test: "TestOpenAPIDocumentMatchesGenerated", Layer: contractLayerGeneratedConsistency,
		Assertions:  "generates OpenAPI; UPDATE=1 writes openapi/train.json; committed and embedded openapi/train.json match generation byte for byte",
		Overlaps:    "TestContractGeneratedFiles and TestContractFilesMatchGenerated for OpenAPI bytes, embedded bytes and UPDATE; repeated generation stability not checked here",
		Destination: "WI3 keeps one OpenAPI byte-for-byte check and UPDATE path across openapi_test.go, contract_test.go and contract_files_test.go.",
	},
	{
		File: "openapi_test.go", Test: "TestOpenAPIGenerationIsStable", Layer: contractLayerGeneratedConsistency,
		Assertions:  "two generateOpenAPIDocument outputs are byte equal",
		Overlaps:    "TestContractFilesMatchGenerated repeats the same two-generation stability check",
		Destination: "WI3 retains one OpenAPI stability check and removes the duplicate block.",
	},
	{
		File: "openapi_test.go", Test: "TestOpenAPIDocumentStructure", Layer: contractLayerSchemaSemantics,
		Assertions:                 "committed train.json openapi 3.1.0, constant title devflow and info title/version; unique operation IDs and declared operation method/path; shared Problem schema; every operation carries x-speed-mcp with devflow servers and 200 JSON media; no old event/watch paths or event-stream responses; 410 only on train.claim and train.release",
		Overlaps:                   "TestContractFilesOpenAPI (version, info, operation IDs, method/path, x-speed-mcp, Problem), TestContractOpenAPIDocument (operation IDs/count, Problem), TestOpenAPIRequestAndResponseSchemas (Problem), TestSpecDeclaresOperationsAndAnnotations (export hints)",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 openapi_test.go schema semantics using shared fixtures; retain unique trainOpenAPITitle constant and x-speed-mcp server coverage across all exported operations.",
	},
	{
		File: "openapi_test.go", Test: "TestOpenAPIProjectQueryParameter", Layer: contractLayerSchemaSemantics,
		Assertions:                 "every operation has optional project query parameter with exact description and string schema",
		Overlaps:                   "TestOpenAPIRequestAndResponseSchemas parameter list and optional project, TestToolsInputSchemas project property description, TestSpecRequestAndResponseFields Go query tag project",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 openapi_test.go schema semantics using shared project description and query parameter fixtures; retain once.",
	},
	{
		File: "openapi_test.go", Test: "TestOpenAPIClosedResponseStatuses", Layer: contractLayerSchemaSemantics,
		Assertions:                 "committed train.json closed statuses per operation; declared statuses exclude 413 for request-body operations; 400 problem type scope and other responses empty; 200 media JSON; error media problem+json; 410 only on train.claim and train.release; no event-stream responses",
		Overlaps:                   "TestContractClosedErrorStatuses duplicates the generated-document version; TestContractFilesOpenAPI checks committed statuses and media; TestSpecDeclaresOperationsAndAnnotations checks declared statuses and 400 types",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 openapi_test.go one closed-status test using shared fixtures; remove generated/committed duplicate.",
	},
	{
		File: "openapi_test.go", Test: "TestOpenAPIRetryAfterHeader", Layer: contractLayerSchemaSemantics,
		Assertions:                 "every committed operation declares a 503 response; only rate-limited operations declare 503 Retry-After with description and string schema; non-503 statuses have no Retry-After; declared 503/Retry-After match",
		Overlaps:                   "TestContractRetryAfterHeader duplicates the same logic on generated output; TestContractFilesOpenAPI checks committed Retry-After subset",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 openapi_test.go one Retry-After test using the shared RateLimited fixture; remove duplicate.",
	},
	{
		File: "openapi_test.go", Test: "TestOpenAPIErrorSchemasCarryExtensions", Layer: contractLayerSchemaSemantics,
		Assertions:                 "committed ConflictErrorBody base and extension properties with optional extensions; InvalidRequestErrorBody and Problem properties",
		Overlaps:                   "TestContractErrorSchemas (generated full error schemas), TestContractFilesOpenAPI (error bodies), TestSpecErrorBodyFields (Go error structs)",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 openapi_test.go schema semantics using shared error-body fixtures; remove duplicates after moving unique property checks.",
	},
	{
		File: "openapi_test.go", Test: "TestOpenAPIRequestAndResponseSchemas", Layer: contractLayerSchemaSemantics,
		Assertions:                 "committed train.json 18 response component field sets; ReportLanded/ReportVoided tag required/string/description needles; StatusResponse observed_at description needles; seven request body schemas with required/closed/no project; 13 operations path/query parameter names with required path and optional project; per-operation/status response schema refs including 200 success refs",
		Overlaps:                   "TestContractFilesOpenAPI (response fields, body fields, response refs), TestContractOpenAPIDocument (component fields, request bodies), TestContractErrorSchemas and TestContractFilesOpenAPI (error refs), TestOpenAPIProjectQueryParameter (project parameter), TestSpecRequestAndResponseFields (Go tags), TestSpecAcceptedAtAndObservedAtFields (observed_at description)",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 openapi_test.go schema semantics using shared component, body, parameter and ref fixtures; retain unique Report tag description needles and observed_at schema description.",
	},
	{
		File: "openapi_test.go", Test: "TestOpenAPIPausedStatusUnionSchema", Layer: contractLayerSchemaSemantics,
		Assertions:                 "PausedStatus oneOf has two branches; accepts false and a pause object; rejects true and an object without reason; accepts runtime-marshalled PausedStatus false and object values",
		Overlaps:                   "TestToolsGeneratedSchemasAcceptContractValues validates published PausedStatus false/object/true",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 openapi_test.go schema semantics; retain unique oneOf branch count, missing-reason rejection and runtime-marshalled values.",
	},
	{
		File: "openapi_test.go", Test: "TestOpenAPISubmitResponseStateEnum", Layer: contractLayerSchemaSemantics,
		Assertions:                 "SubmitResponse required order position then accepted_at; accepted_at date-time string and description; state enum consists of accepted/checking/passed/failed; validation accepts each state and rejects voided",
		Overlaps:                   "TestToolsGeneratedSchemasAcceptContractValues submit output states/enum, TestSpecAcceptedAtAndObservedAtFields Go order/type/description, TestOpenAPIRequestAndResponseSchemas SubmitResponse field set",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 openapi_test.go schema semantics using shared submit state and accepted_at fixtures; retain unique required order, date-time format and voided rejection.",
	},
	{
		File: "openapi_test.go", Test: "TestOpenAPIResourceStatusHostedLimitNullability", Layer: contractLayerSchemaSemantics,
		Assertions:                 "committed ResourceStatus max_concurrent_jobs allows null and integer; online, busy, max_concurrent_jobs and in_progress are not required",
		Overlaps:                   "TestContractFilesOpenAPI checks the same ResourceStatus constraints; TestToolsGeneratedSchemasAcceptContractValues checks published max_concurrent_jobs nullability",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 openapi_test.go one resource-nullability test using shared schema fixtures; remove duplicate.",
	},
	{
		File: "tools_gen_test.go", Test: "TestToolsManifestMatchesGenerated", Layer: contractLayerGeneratedConsistency,
		Assertions:  "generates the MCP manifest; UPDATE=1 creates mcp and writes mcp/tools.json; otherwise committed bytes equal generated bytes",
		Overlaps:    "TestContractGeneratedFiles and TestContractFilesMatchGenerated for manifest bytes and UPDATE; TestMCPManifestMatchesOperations reads the committed manifest",
		Destination: "WI3 keeps one manifest byte-for-byte check and UPDATE path across tools_gen_test.go, contract_test.go and contract_files_test.go.",
	},
	{
		File: "tools_gen_test.go", Test: "TestToolsManifestUsesUnifiedErrorCodes", Layer: contractLayerSchemaSemantics,
		Assertions:  "generated MCP manifest contains no retired error codes or legacy URN text and every exported tool description includes invalid-argument",
		Overlaps:    "tested description wording overlaps TestSpecErrorContractUsesUnifiedCodes",
		Destination: "WI3 retains this unified error-code manifest check in tools_gen_test.go.",
	},
	{
		File: "tools_gen_test.go", Test: "TestToolsGenerationIsStable", Layer: contractLayerGeneratedConsistency,
		Assertions:  "two generateToolsManifest outputs are byte equal",
		Overlaps:    "TestContractFilesMatchGenerated repeats the same two-generation stability check",
		Destination: "WI3 retains one manifest stability check and removes the duplicate block.",
	},
	{
		File: "tools_gen_test.go", Test: "TestToolsManifestFormatting", Layer: contractLayerGeneratedConsistency,
		Assertions:  "manifest ends with newline; starts with two-space indented tools object; contains no HTML-escaped angle brackets or ampersands; top-level has only tools",
		Destination: "WI3 retains in tools_gen_test.go; unique envelope and formatting coverage.",
	},
	{
		File: "tools_gen_test.go", Test: "TestToolsDescriptionFallback", Layer: contractLayerGeneratedConsistency,
		Assertions:  "toolsManifestFromSpec through speed manifest.Build description precedence: tool description, then operation description, then summary",
		Destination: "WI3 retains in tools_gen_test.go; unique speed manifest.Build generator behavior.",
	},
	{
		File: "tools_gen_test.go", Test: "TestToolsManifestFiltersOtherServers", Layer: contractLayerGeneratedConsistency,
		Assertions:  "toolsManifestFromSpec through speed manifest.Build keeps only devflow-exported operations in the manifest; a synthetic other-server operation is filtered; generated fragment retains x-speed-mcp servers",
		Destination: "WI3 retains in tools_gen_test.go; unique synthetic speed manifest.Build filtering behavior.",
	},
	{
		File: "tools_test.go", Test: "TestToolsManifestEntries", Layer: contractLayerSchemaSemantics,
		Assertions:                 "generated manifest has 13 tools equal to trainOperations; each tool method/path/hints; non-empty title/description; annotations including destructive pointer and unset openWorld; closed input object; non-nil output schema; JSON success media; tool set complete; removed tools absent; exact manifest tool order",
		Overlaps:                   "TestMCPToolsManifestContract (generated derivation), TestMCPManifestMatchesOperations (committed full fields), TestContractNewOperations (new-operation metadata), TestSpecDeclaresOperationsAndAnnotations (hints)",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 tools_test.go using manifest fixtures; retain exact manifest order and consolidate field checks into shared manifest schema tests.",
	},
	{
		File: "tools_test.go", Test: "TestToolsInputSchemas", Layer: contractLayerSchemaSemantics,
		Assertions:                 "generated manifest tools expose optional described project string; bodies exclude project and are closed; status target required without body; submit body fields/required/optional/closed; cancel id/body properties/required; segment id/project; config project only without required; removed event tools absent",
		Overlaps:                   "TestMCPToolsManifestContract derived input properties/required; TestMCPToolsNewOperationInputSchemas retry/accept/report/sync; TestMCPManifestMatchesOperations committed input properties/required; TestOpenAPIProjectQueryParameter project description",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 tools_test.go shared manifest and operation fixtures; retain full body schema constraints once and dedupe project description checks.",
	},
	{
		File: "tools_test.go", Test: "TestToolsGeneratedSchemasAcceptContractValues", Layer: contractLayerSchemaSemantics,
		Assertions:                 "generated manifest train.submit output state enum and validation; train.segment output states and upgraded voided segment with empty reason; train.status input validation accepts valid and rejects invalid values; published PausedStatus accepts false/object and rejects true; published ResourceStatus max_concurrent_jobs allows null and integer",
		Overlaps:                   "TestOpenAPISubmitResponseStateEnum (submit states), TestOpenAPIPausedStatusUnionSchema (paused union), TestOpenAPIResourceStatusHostedLimitNullability and TestContractFilesOpenAPI (nullable resource limit)",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 tools_test.go semantics using shared state and schema fixtures; retain unique manifest input validation examples and output $defs checks.",
	},
	{
		File: "spec_test.go", Test: "TestSpecDeclaresOperationsAndAnnotations", Layer: contractLayerDeclaration,
		Assertions:                 "exact 13 operations; method/path; non-empty summary/description; public access; export tool presence, devflow servers and hints; sorted declared statuses; 400 problem type scope; 200 media JSON; 400/500/409 body structures; empty 500 problem type; 504 only on sync; removed train.events and train.watch absent; 410 only on train.claim and train.release; no event-stream responses",
		Overlaps:                   "TestContractNewOperations (five new operations), TestToolsManifestEntries and TestMCPToolsManifestContract (hints), TestSpecErrorContractMatchesScope and TestContractNewOperations (400 type), TestContractClosedErrorStatuses and TestOpenAPIClosedResponseStatuses (media)",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI2 declaration layer owner spec_test.go using operation fixtures; absorbs unique declaration assertions from contract_test.go and tools_test.go.",
	},
	{
		File: "spec_test.go", Test: "TestSpecOperationDescriptions", Layer: contractLayerDeclaration,
		Assertions:                 "accept description states no GitHub action; description needles for status, retry, accept and report; every operation carries project scope notes and a 404 description mentioning project; resume does not treat reason as required and its 400 description mentions requested_by missing and optional reason",
		Overlaps:                   "retry/accept/report needles partly appear in TestContractNewOperations; status needles overlap TestContractStatusObservedAtDescription; project query description overlaps TestOpenAPIProjectQueryParameter",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI2 spec_test.go declaration descriptions using shared operation description fixtures; retain unique project scope and resume wording checks.",
	},
	{
		File: "spec_test.go", Test: "TestSpecErrorContractUsesUnifiedCodes", Layer: contractLayerDeclaration,
		Assertions:                 "every operation uses invalid-argument wording and problem type and contains no invalid-request; every operation declares a 400 response and a 503 response describing stopping; only rate-limited operations add Retry-After",
		Overlaps:                   "400 problem type overlaps TestSpecDeclaresOperationsAndAnnotations and TestContractNewOperations; 503 and Retry-After overlap TestContractRetryAfterHeader and TestOpenAPIRetryAfterHeader",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI2 spec_test.go declaration using operation fixtures; retain unique unified error wording and 503 coverage checks.",
	},
	{
		File: "spec_test.go", Test: "TestSpecTrainDeclaration", Layer: contractLayerDeclaration,
		Assertions:                 "trainSpec endpoint api, prefix api, version v1 and empty scope; embedded trainOpenAPIDocument non-empty and equal to trainSpec.Document; UPDATE=1 inspects generated document; Document is valid JSON with an openapi field; ResolvePath and APIRoot values",
		Overlaps:                   "embedded document byte equality overlaps TestContractGeneratedFiles, TestContractFilesMatchGenerated and TestOpenAPIDocumentMatchesGenerated; OpenAPI fields overlap generated consistency and OpenAPI structure tests",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI2 spec_test.go declaration; retain unique trainSpec fields, ResolvePath, APIRoot, UPDATE inspection and the byte-equal embedded document assertion in TestSpecTrainDeclaration, mirrored in the generated consistency layer.",
	},
	{
		File: "spec_test.go", Test: "TestSpecRequestAndResponseFields", Layer: contractLayerSchemaSemantics,
		Assertions:                 "31 Go request/response struct JSON field sets and absence of project JSON field; 22 Go path/query binding tag field sets",
		Overlaps:                   "OpenAPI component fields in TestOpenAPIRequestAndResponseSchemas and TestContractFilesOpenAPI; path/query parameter sets in TestOpenAPIRequestAndResponseSchemas; manifest input properties/required in tools tests; body fields in contract_files_test.go and openapi_test.go",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 schema semantics retained in spec_test.go using shared Go schema fixtures; reconcile against OpenAPI and manifest expectations.",
	},
	{
		File: "spec_test.go", Test: "TestSpecAcceptedAtAndObservedAtFields", Layer: contractLayerSchemaSemantics,
		Assertions:                 "SubmitResponse JSON field order, AcceptedAt type/required/description; StatusResponse.ObservedAt tag description carries six observed_at needles",
		Overlaps:                   "OpenAPI SubmitResponse order/type/description in TestOpenAPISubmitResponseStateEnum; observed_at description in TestContractStatusObservedAtDescription and TestOpenAPIRequestAndResponseSchemas; SubmitResponse field set in TestSpecRequestAndResponseFields",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 schema semantics retained in spec_test.go using shared accepted_at and observed_at fixtures; dedupe description needles after the shared fixture is adopted.",
	},
	{
		File: "spec_test.go", Test: "TestSpecErrorBodyFields", Layer: contractLayerSchemaSemantics,
		Assertions:                 "ErrorBody base problem fields; two error body Go struct field sets; only type and status required; ConflictErrorBody extension fields not required",
		Overlaps:                   "TestContractErrorSchemas, TestOpenAPIErrorSchemasCarryExtensions and TestContractFilesOpenAPI error component schemas",
		CrossLayerMirroringAllowed: true,
		Destination:                "WI4 schema semantics retained in spec_test.go using shared error-body fixtures; dedupe against OpenAPI error schema expectations.",
	},
}

type contractOperationFixture struct {
	ID                  string
	Method              string
	Path                string
	OpenAPIPath         string
	Exported            bool
	ToolServers         []string
	ReadOnly            bool
	Destructive         bool
	Idempotent          bool
	DeclaredStatuses    []int
	OpenAPIStatuses     []string
	HasRequestBody      bool
	RequestBodyRequired bool
	SuccessMediaType    string
	SuccessSchema       string
	// ResponseRefs maps each OpenAPI response status to its component schema.
	ResponseRefs map[string]string
	RateLimited  bool
	PathParams   []string
	QueryParams  []string
	BodyProps    []string
	BodyRequired []string
}

var contractFixtureOperations = []contractOperationFixture{
	{
		ID: "train.status", Method: http.MethodGet, Path: pathStatus, OpenAPIPath: "/trains/targets/{target}/status",
		Exported: true, ToolServers: []string{"devflow"}, ReadOnly: true, Destructive: false, Idempotent: true,
		DeclaredStatuses: []int{200, 400, 404, 409, 500, 502, 503},
		OpenAPIStatuses:  []string{"200", "400", "404", "409", "500", "502", "503"},
		SuccessMediaType: "application/json", SuccessSchema: "StatusResponse",
		ResponseRefs: map[string]string{"200": "StatusResponse", "400": "InvalidRequestErrorBody", "404": "Problem", "409": "ConflictErrorBody", "500": "Problem", "502": "Problem", "503": "Problem"},
		RateLimited:  true,
		PathParams:   []string{"target"},
		QueryParams:  []string{"project"},
	},
	{
		ID: "train.submit", Method: http.MethodPost, Path: pathSubmit, OpenAPIPath: "/trains/submit",
		Exported: true, ToolServers: []string{"devflow"}, ReadOnly: false, Destructive: true, Idempotent: true,
		DeclaredStatuses:    []int{200, 400, 404, 409, 415, 500, 502, 503},
		OpenAPIStatuses:     []string{"200", "400", "404", "409", "413", "415", "500", "502", "503"},
		HasRequestBody:      true,
		RequestBodyRequired: true,
		SuccessMediaType:    "application/json", SuccessSchema: "SubmitResponse",
		ResponseRefs: map[string]string{"200": "SubmitResponse", "400": "InvalidRequestErrorBody", "404": "Problem", "409": "ConflictErrorBody", "413": "Problem", "415": "Problem", "500": "Problem", "502": "Problem", "503": "Problem"},
		RateLimited:  true,
		QueryParams:  []string{"project"},
		BodyProps:    []string{"target", "branch", "head", "base", "tag", "requested_by", "mode", "reason"},
		BodyRequired: []string{"target", "branch", "head", "base", "requested_by"},
	},
	{
		ID: "train.cancel", Method: http.MethodPost, Path: pathCancel, OpenAPIPath: "/trains/segments/{id}/cancel",
		Exported: true, ToolServers: []string{"devflow"}, ReadOnly: false, Destructive: true, Idempotent: false,
		DeclaredStatuses:    []int{200, 400, 404, 409, 415, 500, 503},
		OpenAPIStatuses:     []string{"200", "400", "404", "409", "413", "415", "500", "503"},
		HasRequestBody:      true,
		RequestBodyRequired: true,
		SuccessMediaType:    "application/json", SuccessSchema: "CancelResponse",
		ResponseRefs: map[string]string{"200": "CancelResponse", "400": "Problem", "404": "Problem", "409": "ConflictErrorBody", "413": "Problem", "415": "Problem", "500": "Problem", "503": "Problem"},
		PathParams:   []string{"id"},
		QueryParams:  []string{"project"},
		BodyProps:    []string{"reason", "requested_by"},
		BodyRequired: []string{"reason", "requested_by"},
	},
	{
		ID: "train.retry", Method: http.MethodPost, Path: pathRetry, OpenAPIPath: "/trains/segments/{id}/retry",
		Exported: true, ToolServers: []string{"devflow"}, ReadOnly: false, Destructive: false, Idempotent: false,
		DeclaredStatuses:    []int{200, 400, 404, 409, 415, 500, 503},
		OpenAPIStatuses:     []string{"200", "400", "404", "409", "413", "415", "500", "503"},
		HasRequestBody:      true,
		RequestBodyRequired: true,
		SuccessMediaType:    "application/json", SuccessSchema: "RetryResponse",
		ResponseRefs: map[string]string{"200": "RetryResponse", "400": "Problem", "404": "Problem", "409": "Problem", "413": "Problem", "415": "Problem", "500": "Problem", "503": "Problem"},
		PathParams:   []string{"id"},
		QueryParams:  []string{"project"},
		BodyProps:    []string{"requested_by"},
		BodyRequired: []string{"requested_by"},
	},
	{
		ID: "train.accept", Method: http.MethodPost, Path: pathAccept, OpenAPIPath: "/trains/segments/{id}/accept",
		Exported: true, ToolServers: []string{"devflow"}, ReadOnly: false, Destructive: false, Idempotent: false,
		DeclaredStatuses:    []int{200, 400, 404, 409, 415, 500, 503},
		OpenAPIStatuses:     []string{"200", "400", "404", "409", "413", "415", "500", "503"},
		HasRequestBody:      true,
		RequestBodyRequired: true,
		SuccessMediaType:    "application/json", SuccessSchema: "AcceptResponse",
		ResponseRefs: map[string]string{"200": "AcceptResponse", "400": "Problem", "404": "Problem", "409": "Problem", "413": "Problem", "415": "Problem", "500": "Problem", "503": "Problem"},
		PathParams:   []string{"id"},
		QueryParams:  []string{"project"},
		BodyProps:    []string{"reason", "requested_by"},
		BodyRequired: []string{"reason", "requested_by"},
	},
	{
		ID: "train.segment", Method: http.MethodGet, Path: pathSegment, OpenAPIPath: "/trains/segments/{id}",
		Exported: true, ToolServers: []string{"devflow"}, ReadOnly: true, Destructive: false, Idempotent: true,
		DeclaredStatuses: []int{200, 400, 404, 500, 503},
		OpenAPIStatuses:  []string{"200", "400", "404", "500", "503"},
		SuccessMediaType: "application/json", SuccessSchema: "SegmentResponse",
		ResponseRefs: map[string]string{"200": "SegmentResponse", "400": "Problem", "404": "Problem", "500": "Problem", "503": "Problem"},
		PathParams:   []string{"id"},
		QueryParams:  []string{"project"},
	},
	{
		ID: "train.report", Method: http.MethodGet, Path: pathReport, OpenAPIPath: "/trains/targets/{target}/report",
		Exported: true, ToolServers: []string{"devflow"}, ReadOnly: true, Destructive: false, Idempotent: true,
		DeclaredStatuses: []int{200, 400, 404, 500, 503},
		OpenAPIStatuses:  []string{"200", "400", "404", "500", "503"},
		SuccessMediaType: "application/json", SuccessSchema: "ReportResponse",
		ResponseRefs: map[string]string{"200": "ReportResponse", "400": "InvalidRequestErrorBody", "404": "Problem", "500": "Problem", "503": "Problem"},
		PathParams:   []string{"target"},
		QueryParams:  []string{"project", "since", "limit"},
	},
	{
		ID: "train.sync", Method: http.MethodPost, Path: pathSync, OpenAPIPath: "/trains/targets/{target}/sync",
		Exported: true, ToolServers: []string{"devflow"}, ReadOnly: false, Destructive: false, Idempotent: true,
		DeclaredStatuses: []int{200, 400, 404, 409, 500, 502, 503, 504},
		OpenAPIStatuses:  []string{"200", "400", "404", "409", "500", "502", "503", "504"},
		SuccessMediaType: "application/json", SuccessSchema: "SyncResponse",
		ResponseRefs: map[string]string{"200": "SyncResponse", "400": "InvalidRequestErrorBody", "404": "Problem", "409": "Problem", "500": "Problem", "502": "Problem", "503": "Problem", "504": "Problem"},
		RateLimited:  true,
		PathParams:   []string{"target"},
		QueryParams:  []string{"project"},
	},
	{
		ID: "train.pause", Method: http.MethodPost, Path: pathPause, OpenAPIPath: "/trains/targets/{target}/pause",
		Exported: true, ToolServers: []string{"devflow"}, ReadOnly: false, Destructive: false, Idempotent: true,
		DeclaredStatuses:    []int{200, 400, 404, 415, 500, 503},
		OpenAPIStatuses:     []string{"200", "400", "404", "413", "415", "500", "503"},
		HasRequestBody:      true,
		RequestBodyRequired: true,
		SuccessMediaType:    "application/json", SuccessSchema: "PauseResponse",
		ResponseRefs: map[string]string{"200": "PauseResponse", "400": "InvalidRequestErrorBody", "404": "Problem", "413": "Problem", "415": "Problem", "500": "Problem", "503": "Problem"},
		PathParams:   []string{"target"},
		QueryParams:  []string{"project"},
		BodyProps:    []string{"reason", "requested_by"},
		BodyRequired: []string{"reason", "requested_by"},
	},
	{
		ID: "train.resume", Method: http.MethodPost, Path: pathResume, OpenAPIPath: "/trains/targets/{target}/resume",
		Exported: true, ToolServers: []string{"devflow"}, ReadOnly: false, Destructive: false, Idempotent: false,
		DeclaredStatuses:    []int{200, 400, 404, 409, 415, 500, 503},
		OpenAPIStatuses:     []string{"200", "400", "404", "409", "413", "415", "500", "503"},
		HasRequestBody:      true,
		RequestBodyRequired: true,
		SuccessMediaType:    "application/json", SuccessSchema: "ResumeResponse",
		ResponseRefs: map[string]string{"200": "ResumeResponse", "400": "InvalidRequestErrorBody", "404": "Problem", "409": "Problem", "413": "Problem", "415": "Problem", "500": "Problem", "503": "Problem"},
		PathParams:   []string{"target"},
		QueryParams:  []string{"project"},
		BodyProps:    []string{"reason", "requested_by"},
		BodyRequired: []string{"requested_by"},
	},
	{
		ID: "train.claim", Method: http.MethodPost, Path: pathClaim, OpenAPIPath: "/trains/targets/{target}/claim",
		Exported: true, ToolServers: []string{"devflow"}, ReadOnly: false, Destructive: false, Idempotent: true,
		DeclaredStatuses:    []int{200, 400, 401, 404, 409, 410, 415, 500, 502, 503},
		OpenAPIStatuses:     []string{"200", "400", "401", "404", "409", "410", "413", "415", "500", "502", "503"},
		HasRequestBody:      true,
		RequestBodyRequired: true,
		SuccessMediaType:    "application/json", SuccessSchema: "ClaimResponse",
		ResponseRefs: map[string]string{"200": "ClaimResponse", "400": "InvalidRequestErrorBody", "401": "Problem", "404": "Problem", "409": "ConflictErrorBody", "410": "Problem", "413": "Problem", "415": "Problem", "500": "Problem", "502": "Problem", "503": "Problem"},
		RateLimited:  true,
		PathParams:   []string{"target"},
		QueryParams:  []string{"project"},
		BodyProps:    []string{"tag", "requested_by", "segments"},
		BodyRequired: []string{"requested_by"},
	},
	{
		ID: "train.release", Method: http.MethodPost, Path: pathRelease, OpenAPIPath: "/trains/targets/{target}/release",
		Exported: true, ToolServers: []string{"devflow"}, ReadOnly: false, Destructive: false, Idempotent: false,
		DeclaredStatuses: []int{200, 400, 401, 404, 410, 500, 503},
		OpenAPIStatuses:  []string{"200", "400", "401", "404", "410", "500", "503"},
		SuccessMediaType: "application/json", SuccessSchema: "ReleaseResponse",
		ResponseRefs: map[string]string{"200": "ReleaseResponse", "400": "InvalidRequestErrorBody", "401": "Problem", "404": "Problem", "410": "Problem", "500": "Problem", "503": "Problem"},
		PathParams:   []string{"target"},
		QueryParams:  []string{"project"},
	},
	{
		ID: "train.config", Method: http.MethodGet, Path: pathConfig, OpenAPIPath: "/trains/config",
		Exported: true, ToolServers: []string{"devflow"}, ReadOnly: true, Destructive: false, Idempotent: true,
		DeclaredStatuses: []int{200, 400, 404, 500, 503},
		OpenAPIStatuses:  []string{"200", "400", "404", "500", "503"},
		SuccessMediaType: "application/json", SuccessSchema: "ConfigResponse",
		ResponseRefs: map[string]string{"200": "ConfigResponse", "400": "Problem", "404": "Problem", "500": "Problem", "503": "Problem"},
		QueryParams:  []string{"project"},
	},
}

var contractFixtureRateLimitedOperations = map[string]bool{
	"train.status": true,
	"train.submit": true,
	"train.sync":   true,
	"train.claim":  true,
}

var contractFixtureManifestOrder = []string{
	"train.config",
	"train.segment",
	"train.accept",
	"train.cancel",
	"train.retry",
	"train.submit",
	"train.claim",
	"train.pause",
	"train.release",
	"train.report",
	"train.resume",
	"train.status",
	"train.sync",
}

type contractManifestEntryFixture struct {
	Name             string
	InputProperties  []string
	InputRequired    []string
	OutputProperties []string
	OutputRequired   []string
}

var contractFixtureManifestEntries = []contractManifestEntryFixture{
	{
		Name:             "train.status",
		InputProperties:  []string{"project", "target"},
		InputRequired:    []string{"target"},
		OutputProperties: []string{"broken", "next_base", "observed_at", "paused", "resources", "segments", "submit_window", "target", "target_head"},
		OutputRequired:   []string{"broken", "next_base", "observed_at", "paused", "resources", "segments", "submit_window", "target", "target_head"},
	},
	{
		Name:             "train.submit",
		InputProperties:  []string{"body", "project"},
		InputRequired:    []string{"body"},
		OutputProperties: []string{"accepted_at", "position", "segment_id", "state", "voided_segments"},
		OutputRequired:   []string{"accepted_at", "position", "segment_id", "state", "voided_segments"},
	},
	{
		Name:             "train.cancel",
		InputProperties:  []string{"body", "id", "project"},
		InputRequired:    []string{"body", "id"},
		OutputProperties: []string{"next_base", "voided_segments"},
		OutputRequired:   []string{"next_base", "voided_segments"},
	},
	{
		Name:             "train.retry",
		InputProperties:  []string{"body", "id", "project"},
		InputRequired:    []string{"body", "id"},
		OutputProperties: []string{"state"},
		OutputRequired:   []string{"state"},
	},
	{
		Name:             "train.accept",
		InputProperties:  []string{"body", "id", "project"},
		InputRequired:    []string{"body", "id"},
		OutputProperties: []string{"state"},
		OutputRequired:   []string{"state"},
	},
	{
		Name:             "train.segment",
		InputProperties:  []string{"id", "project"},
		InputRequired:    []string{"id"},
		OutputProperties: []string{"accepted_failure", "base", "branch", "failed", "failure", "head", "landed_at", "segment_id", "state", "tag", "target", "voided"},
		OutputRequired:   []string{"accepted_failure", "base", "branch", "failed", "head", "segment_id", "state", "tag", "target"},
	},
	{
		Name:             "train.report",
		InputProperties:  []string{"limit", "project", "since", "target"},
		InputRequired:    []string{"target"},
		OutputProperties: []string{"breakages", "checks", "from", "has_more", "landed", "performance", "rates", "retries", "target", "to", "urgent_inserts", "voided"},
		OutputRequired:   []string{"breakages", "checks", "from", "has_more", "landed", "performance", "rates", "retries", "target", "to", "urgent_inserts", "voided"},
	},
	{
		Name:             "train.sync",
		InputProperties:  []string{"project", "target"},
		InputRequired:    []string{"target"},
		OutputProperties: []string{"observed_at"},
		OutputRequired:   []string{"observed_at"},
	},
	{
		Name:             "train.pause",
		InputProperties:  []string{"body", "project", "target"},
		InputRequired:    []string{"body", "target"},
		OutputProperties: []string{"landing_segment_id", "reason", "since", "state"},
		OutputRequired:   []string{"reason", "since", "state"},
	},
	{
		Name:             "train.resume",
		InputProperties:  []string{"body", "project", "target"},
		InputRequired:    []string{"body", "target"},
		OutputProperties: []string{"state"},
		OutputRequired:   []string{"state"},
	},
	{
		Name:             "train.claim",
		InputProperties:  []string{"body", "project", "target"},
		InputRequired:    []string{"body", "target"},
		OutputProperties: []string{"expires_at", "holder", "next_base", "position", "segments", "state", "window_id"},
		OutputRequired:   []string{"expires_at", "holder", "next_base", "position", "segments", "state", "window_id"},
	},
	{
		Name:             "train.release",
		InputProperties:  []string{"project", "target"},
		InputRequired:    []string{"target"},
		OutputProperties: []string{"end_reason", "state", "window_id"},
		OutputRequired:   []string{"end_reason", "state", "window_id"},
	},
	{
		Name:             "train.config",
		InputProperties:  []string{"project"},
		InputRequired:    nil,
		OutputProperties: []string{"allowed_targets", "cleanup_interval", "default_target", "event_retention", "failure_timeout", "history_retention", "max_concurrent_jobs", "max_targets", "poll_interval", "self_hosted_labels", "submit_window_timeout", "targets", "train_capacity"},
		OutputRequired:   []string{"allowed_targets", "cleanup_interval", "default_target", "event_retention", "failure_timeout", "history_retention", "max_concurrent_jobs", "max_targets", "poll_interval", "self_hosted_labels", "submit_window_timeout", "targets", "train_capacity"},
	},
}

type contractGoSchemaFixture struct {
	Name       string
	Value      any
	JSONFields []string
}

var contractFixtureGoSchemas = []contractGoSchemaFixture{
	{"StatusResponse", StatusResponse{}, []string{"target", "target_head", "next_base", "segments", "resources", "broken", "paused", "submit_window", "observed_at"}},
	{"SegmentStatus", SegmentStatus{}, []string{"segment_id", "kind", "branch", "base", "head", "state", "check_pr", "tag", "requested_by", "accepted_at", "blocked_by", "blocked_detail", "failure"}},
	{"SegmentRequest", SegmentRequest{}, nil},
	{"SegmentResponse", SegmentResponse{}, []string{"segment_id", "target", "branch", "base", "head", "tag", "state", "accepted_failure", "failed", "voided", "landed_at", "failure"}},
	{"SegmentVoided", SegmentVoided{}, []string{"reason", "reason_detail", "at"}},
	{"SubmitRequest", SubmitRequest{}, []string{"target", "branch", "head", "base", "tag", "requested_by", "mode", "reason"}},
	{"SubmitResponse", SubmitResponse{}, []string{"segment_id", "state", "position", "accepted_at", "voided_segments"}},
	{"CancelRequest", CancelRequest{}, []string{"reason", "requested_by"}},
	{"CancelResponse", CancelResponse{}, []string{"voided_segments", "next_base"}},
	{"RetryRequest", RetryRequest{}, []string{"requested_by"}},
	{"RetryResponse", RetryResponse{}, []string{"state"}},
	{"AcceptRequest", AcceptRequest{}, []string{"reason", "requested_by"}},
	{"AcceptResponse", AcceptResponse{}, []string{"state"}},
	{"ReportResponse", ReportResponse{}, []string{"target", "from", "to", "landed", "voided", "checks", "rates", "breakages", "retries", "urgent_inserts", "performance", "has_more"}},
	{"ReportLanded", ReportLanded{}, []string{"segment_id", "tag", "base", "head", "landed_at", "duration_seconds", "check_pr"}},
	{"ReportVoided", ReportVoided{}, []string{"segment_id", "tag", "reason", "reason_detail", "voided_at"}},
	{"ReportBreakage", ReportBreakage{}, []string{"since", "failing", "closed_at"}},
	{"ReportChecks", ReportChecks{}, []string{"runs", "passed", "failed", "median_run_seconds"}},
	{"ReportRates", ReportRates{}, []string{"first_pass", "first_pass_numerator", "first_pass_denominator", "median_time_to_land_seconds"}},
	{"ReportPerformance", ReportPerformance{}, []string{"histograms", "jobs"}},
	{"ReportHistogram", ReportHistogram{}, []string{"name", "labels", "bounds", "counts", "sum_seconds", "count", "p50_seconds", "p90_seconds", "p99_seconds"}},
	{"ReportJob", ReportJob{}, []string{"name", "runs", "passed", "failed", "median_seconds", "p90_seconds"}},
	{"ReportHasMore", ReportHasMore{}, []string{"landed", "voided", "breakages"}},
	{"SyncRequest", SyncRequest{}, nil},
	{"SyncResponse", SyncResponse{}, []string{"observed_at"}},
	{"PauseRequest", PauseRequest{}, []string{"reason", "requested_by"}},
	{"PauseResponse", PauseResponse{}, []string{"state", "since", "reason", "landing_segment_id"}},
	{"ResumeRequest", ResumeRequest{}, []string{"reason", "requested_by"}},
	{"ResumeResponse", ResumeResponse{}, []string{"state"}},
	{"ConfigRequest", ConfigRequest{}, nil},
	{"ConfigResponse", ConfigResponse{}, []string{"default_target", "allowed_targets", "max_targets", "targets", "train_capacity", "poll_interval", "failure_timeout", "submit_window_timeout", "max_concurrent_jobs", "self_hosted_labels", "history_retention", "event_retention", "cleanup_interval"}},
	{"TargetConfig", TargetConfig{}, []string{"name", "source"}},
	{"FailureCheck", FailureCheck{}, []string{"check", "app_id", "source", "run_id", "job", "tests", "conclusion", "state", "log_url", "target_url"}},
	{"FailureEvidence", FailureEvidence{}, []string{"checks", "diff_files", "diff_file_count", "attempts"}},
	{"BreakageStatus", BreakageStatus{}, []string{"since", "failing", "last_passed"}},
	{"SubmitWindowStatus", SubmitWindowStatus{}, []string{"holder", "waiting"}},
	{"SubmitWindowHolderStatus", SubmitWindowHolderStatus{}, []string{"tag", "requested_by", "segments", "submitted", "granted_at", "expires_at"}},
	{"SubmitWindowWaiter", SubmitWindowWaiter{}, []string{"tag", "requested_by", "claimed_at"}},
	{"ClaimResponse", ClaimResponse{}, []string{"window_id", "state", "segments", "position", "next_base", "expires_at", "holder"}},
	{"SubmitWindowHolder", SubmitWindowHolder{}, []string{"tag", "requested_by", "expires_at"}},
	{"ReleaseResponse", ReleaseResponse{}, []string{"window_id", "state", "end_reason"}},
}

type contractGoBindingFixture struct {
	Name   string
	Value  any
	Tag    string
	Fields []string
}

var contractFixtureGoBindings = []contractGoBindingFixture{
	{"StatusRequest", StatusRequest{}, "path", []string{"target"}},
	{"StatusRequest", StatusRequest{}, "query", []string{"project"}},
	{"SubmitRequest", SubmitRequest{}, "query", []string{"project"}},
	{"CancelRequest", CancelRequest{}, "path", []string{"id"}},
	{"CancelRequest", CancelRequest{}, "query", []string{"project"}},
	{"RetryRequest", RetryRequest{}, "path", []string{"id"}},
	{"RetryRequest", RetryRequest{}, "query", []string{"project"}},
	{"AcceptRequest", AcceptRequest{}, "path", []string{"id"}},
	{"AcceptRequest", AcceptRequest{}, "query", []string{"project"}},
	{"SegmentRequest", SegmentRequest{}, "path", []string{"id"}},
	{"SegmentRequest", SegmentRequest{}, "query", []string{"project"}},
	{"ReportRequest", ReportRequest{}, "path", []string{"target"}},
	{"ReportRequest", ReportRequest{}, "query", []string{"project", "since", "limit"}},
	{"SyncRequest", SyncRequest{}, "path", []string{"target"}},
	{"SyncRequest", SyncRequest{}, "query", []string{"project"}},
	{"PauseRequest", PauseRequest{}, "path", []string{"target"}},
	{"PauseRequest", PauseRequest{}, "query", []string{"project"}},
	{"ResumeRequest", ResumeRequest{}, "path", []string{"target"}},
	{"ResumeRequest", ResumeRequest{}, "query", []string{"project"}},
	{"ClaimRequest", ClaimRequest{}, "path", []string{"target"}},
	{"ClaimRequest", ClaimRequest{}, "query", []string{"project"}},
	{"ReleaseRequest", ReleaseRequest{}, "path", []string{"target"}},
	{"ReleaseRequest", ReleaseRequest{}, "query", []string{"project"}},
	{"ConfigRequest", ConfigRequest{}, "query", []string{"project"}},
}

type contractErrorBodyFixture struct {
	Name            string
	ExtensionFields []string
}

var (
	contractFixtureProblemFields   = []string{"type", "title", "status", "detail", "instance"}
	contractFixtureProblemRequired = []string{"type", "status"}
)

var contractFixtureErrorBodies = []contractErrorBodyFixture{
	{"Problem", nil},
	{"InvalidRequestErrorBody", []string{"target", "allowed_targets"}},
	{"ConflictErrorBody", []string{"next_base", "current_target_head", "insert_points", "actual_head", "branch_in_flight", "capacity", "max_targets", "landing_segment_id", "window_holder"}},
}

var contractFixtureComponentSchemas = []string{
	"Problem", "StatusResponse", "SegmentStatus", "SegmentResponse", "SegmentVoided", "FailureEvidence", "FailureCheck", "BreakageStatus",
	"ResourceStatus", "PausedStatus", "SubmitResponse", "CancelResponse", "RetryResponse", "AcceptResponse",
	"ReportResponse", "ReportLanded", "ReportVoided", "ReportBreakage", "ReportChecks",
	"ReportRates", "ReportPerformance", "ReportHistogram", "ReportJob", "ReportHasMore", "SyncResponse",
	"PauseResponse", "ResumeResponse", "ConfigResponse", "TargetConfig", "InvalidRequestErrorBody",
	"ConflictErrorBody", "SubmitWindowStatus", "SubmitWindowHolderStatus", "SubmitWindowWaiter",
	"ClaimResponse", "ReleaseResponse", "SubmitWindowHolder",
}

type contractComponentSchemaFixture struct {
	Name           string
	Properties     []string
	RequiredFields []string
}

var contractFixtureComponentSchemasByType = []contractComponentSchemaFixture{
	{Name: "AcceptResponse", Properties: []string{"state"}, RequiredFields: []string{"state"}},
	{Name: "BreakageStatus", Properties: []string{"failing", "last_passed", "since"}, RequiredFields: []string{"failing", "last_passed", "since"}},
	{Name: "CancelResponse", Properties: []string{"next_base", "voided_segments"}, RequiredFields: []string{"next_base", "voided_segments"}},
	{Name: "ConfigResponse", Properties: []string{"allowed_targets", "cleanup_interval", "default_target", "event_retention", "failure_timeout", "history_retention", "max_concurrent_jobs", "max_targets", "poll_interval", "self_hosted_labels", "submit_window_timeout", "targets", "train_capacity"}, RequiredFields: []string{"allowed_targets", "cleanup_interval", "default_target", "event_retention", "failure_timeout", "history_retention", "max_concurrent_jobs", "max_targets", "poll_interval", "self_hosted_labels", "submit_window_timeout", "targets", "train_capacity"}},
	{Name: "ConflictErrorBody", Properties: []string{"actual_head", "branch_in_flight", "capacity", "current_target_head", "detail", "insert_points", "instance", "landing_segment_id", "max_targets", "next_base", "status", "title", "type", "window_holder"}, RequiredFields: []string{"status", "type"}},
	{Name: "FailureCheck", Properties: []string{"app_id", "check", "conclusion", "job", "log_url", "run_id", "source", "state", "target_url", "tests"}, RequiredFields: []string{"app_id", "check", "conclusion", "job", "log_url", "run_id", "source", "state", "target_url", "tests"}},
	{Name: "FailureEvidence", Properties: []string{"attempts", "checks", "diff_file_count", "diff_files"}, RequiredFields: []string{"attempts", "checks", "diff_file_count", "diff_files"}},
	{Name: "InvalidRequestErrorBody", Properties: []string{"allowed_targets", "detail", "instance", "status", "target", "title", "type"}, RequiredFields: []string{"status", "type"}},
	{Name: "PauseResponse", Properties: []string{"landing_segment_id", "reason", "since", "state"}, RequiredFields: []string{"reason", "since", "state"}},
	{Name: "Problem", Properties: []string{"detail", "instance", "status", "title", "type"}, RequiredFields: []string{"status", "type"}},
	{Name: "ReportBreakage", Properties: []string{"closed_at", "failing", "since"}, RequiredFields: []string{"failing", "since"}},
	{Name: "ReportChecks", Properties: []string{"failed", "median_run_seconds", "passed", "runs"}, RequiredFields: []string{"failed", "median_run_seconds", "passed", "runs"}},
	{Name: "ReportHasMore", Properties: []string{"breakages", "landed", "voided"}, RequiredFields: []string{"breakages", "landed", "voided"}},
	{Name: "ReportHistogram", Properties: []string{"bounds", "count", "counts", "labels", "name", "p50_seconds", "p90_seconds", "p99_seconds", "sum_seconds"}, RequiredFields: []string{"bounds", "count", "counts", "labels", "name", "p50_seconds", "p90_seconds", "p99_seconds", "sum_seconds"}},
	{Name: "ReportJob", Properties: []string{"failed", "median_seconds", "name", "p90_seconds", "passed", "runs"}, RequiredFields: []string{"failed", "median_seconds", "name", "p90_seconds", "passed", "runs"}},
	{Name: "ReportLanded", Properties: []string{"base", "check_pr", "duration_seconds", "head", "landed_at", "segment_id", "tag"}, RequiredFields: []string{"base", "check_pr", "duration_seconds", "head", "landed_at", "segment_id", "tag"}},
	{Name: "ReportPerformance", Properties: []string{"histograms", "jobs"}, RequiredFields: []string{"histograms", "jobs"}},
	{Name: "ReportRates", Properties: []string{"first_pass", "first_pass_denominator", "first_pass_numerator", "median_time_to_land_seconds"}, RequiredFields: []string{"first_pass_denominator", "first_pass_numerator", "median_time_to_land_seconds"}},
	{Name: "ReportResponse", Properties: []string{"breakages", "checks", "from", "has_more", "landed", "performance", "rates", "retries", "target", "to", "urgent_inserts", "voided"}, RequiredFields: []string{"breakages", "checks", "from", "has_more", "landed", "performance", "rates", "retries", "target", "to", "urgent_inserts", "voided"}},
	{Name: "ReportVoided", Properties: []string{"reason", "reason_detail", "segment_id", "tag", "voided_at"}, RequiredFields: []string{"reason", "reason_detail", "segment_id", "tag", "voided_at"}},
	{Name: "ResourceStatus", Properties: []string{"available", "busy", "in_progress", "max_concurrent_jobs", "online", "pending"}, RequiredFields: []string{"available", "pending"}},
	{Name: "ResumeResponse", Properties: []string{"state"}, RequiredFields: []string{"state"}},
	{Name: "RetryResponse", Properties: []string{"state"}, RequiredFields: []string{"state"}},
	{Name: "SegmentResponse", Properties: []string{"accepted_failure", "base", "branch", "failed", "failure", "head", "landed_at", "segment_id", "state", "tag", "target", "voided"}, RequiredFields: []string{"accepted_failure", "base", "branch", "failed", "head", "segment_id", "state", "tag", "target"}},
	{Name: "SegmentStatus", Properties: []string{"accepted_at", "base", "blocked_by", "blocked_detail", "branch", "check_pr", "failure", "head", "kind", "requested_by", "segment_id", "state", "tag"}, RequiredFields: []string{"accepted_at", "base", "blocked_by", "blocked_detail", "branch", "check_pr", "failure", "head", "kind", "requested_by", "segment_id", "state", "tag"}},
	{Name: "SegmentVoided", Properties: []string{"at", "reason", "reason_detail"}, RequiredFields: []string{"at", "reason", "reason_detail"}},
	{Name: "StatusResponse", Properties: []string{"broken", "next_base", "observed_at", "paused", "resources", "segments", "submit_window", "target", "target_head"}, RequiredFields: []string{"broken", "next_base", "observed_at", "paused", "resources", "segments", "submit_window", "target", "target_head"}},
	{Name: "SubmitResponse", Properties: []string{"accepted_at", "position", "segment_id", "state", "voided_segments"}, RequiredFields: []string{"accepted_at", "position", "segment_id", "state", "voided_segments"}},
	{Name: "SubmitWindowHolder", Properties: []string{"expires_at", "requested_by", "tag"}, RequiredFields: []string{"expires_at", "requested_by", "tag"}},
	{Name: "SubmitWindowHolderStatus", Properties: []string{"expires_at", "granted_at", "requested_by", "segments", "submitted", "tag"}, RequiredFields: []string{"expires_at", "granted_at", "requested_by", "segments", "submitted", "tag"}},
	{Name: "SubmitWindowStatus", Properties: []string{"holder", "waiting"}, RequiredFields: []string{"holder", "waiting"}},
	{Name: "SubmitWindowWaiter", Properties: []string{"claimed_at", "requested_by", "tag"}, RequiredFields: []string{"claimed_at", "requested_by", "tag"}},
	{Name: "ClaimResponse", Properties: []string{"expires_at", "holder", "next_base", "position", "segments", "state", "window_id"}, RequiredFields: []string{"expires_at", "holder", "next_base", "position", "segments", "state", "window_id"}},
	{Name: "ReleaseResponse", Properties: []string{"end_reason", "state", "window_id"}, RequiredFields: []string{"end_reason", "state", "window_id"}},
	{Name: "SyncResponse", Properties: []string{"observed_at"}, RequiredFields: []string{"observed_at"}},
	{Name: "TargetConfig", Properties: []string{"name", "source"}, RequiredFields: []string{"name", "source"}},
}

const contractFixtureProjectDescription = "Project full name owner/repo; omitted uses the current session's default project; HTTP calls without a session must provide it."

var contractFixtureProjectScopeNeedles = []string{
	"project query parameter",
	"project full name owner/repo",
	"current session's default project",
	"HTTP calls without a session must provide it",
	"404 not-found when the project does not exist",
}

var contractFixtureObservedAtNeedles = []string{
	"the target head in the snapshot was last recorded from GitHub",
	"updated by the periodic tick, sync or landing",
	"submit validation also reads GitHub but does not update it",
	"not the time of this query",
	"earlier than this call",
	"accepted_at of a segment in the same response",
}

var contractFixtureOperationDescriptionNeedles = map[string][]string{
	"train.status": {
		"the target head in the snapshot was last recorded from GitHub",
		"updated by the periodic tick, sync or landing",
		"submit validation also reads GitHub but does not update it",
		"not the time of this query",
		"earlier than this call",
		"accepted_at of a segment in the same response",
	},
	"train.retry":  {"rerun_failed_jobs", "GitHub", "rerun passes", "lands as usual", "train.accept is not needed"},
	"train.accept": {"no GitHub action", "decides to land with this failure", "requiring a passing run", "intermittent failure"},
	"train.report": {"SQLite", "no GitHub call", "end after their segment is decided", "excludes runs the service itself stopped", "cancel_run action", "conclusion cancelled", "24 hours after it started", "each check when it completes", "still-running workflow", "appear only in performance.jobs"},
	"train.sync":   {"GitHub", "30 seconds"},
}

var contractFixtureReportTagDescriptionNeedles = map[string][]string{
	"ReportLanded": {"empty when no tag was supplied"},
	"ReportVoided": {"empty when no tag was supplied", "segment record is no longer available"},
}

var (
	contractFixtureSubmitStates         = []string{"accepted", "checking", "passed", "failed"}
	contractFixtureSegmentStates        = []string{"accepted", "checking", "failed", "passed"}
	contractFixtureSegmentResponseState = []string{"accepted", "checking", "passed", "failed", "landed", "voided"}
	contractFixtureBlockedByEnum        = []string{"failure_pending", "branch_protected", "breakage", "paused", "resources", "predecessor_not_landed", "waiting_for_check", "none"}
	contractFixtureSegmentVoidedReasons = []string{"", "cancelled", "superseded", "timeout", "target_changed", "urgent_insert", "branch_changed", "target_missing"}
	contractFixtureSubmitModeEnum       = []string{"normal", "urgent"}
	contractFixturePublicCursorSchemas  = []string{"StatusResponse", "SubmitResponse", "CancelResponse", "RetryResponse", "AcceptResponse", "SyncResponse"}
	contractFixtureSegmentOptional      = []string{"failure", "landed_at", "voided"}
)

func TestContractFixturesMatchSpec(t *testing.T) {
	if err := checkContractCoverageMatrix(); err != nil {
		t.Fatal(err)
	}
	if len(contractFixtureOperations) != 13 {
		t.Fatalf("contract fixtures have %d operations, want 13", len(contractFixtureOperations))
	}
	byID := make(map[string]contractOperationFixture, len(contractFixtureOperations))
	for _, fixture := range contractFixtureOperations {
		if _, duplicate := byID[fixture.ID]; duplicate {
			t.Errorf("operation fixture %q appears more than once", fixture.ID)
		}
		byID[fixture.ID] = fixture
		if got := openAPIPath(fixture.Path); got != fixture.OpenAPIPath {
			t.Errorf("%s OpenAPIPath fixture = %q, want %q", fixture.ID, fixture.OpenAPIPath, got)
		}
		if fixture.HasRequestBody {
			if len(fixture.BodyProps) == 0 {
				t.Errorf("%s has a request body fixture without properties", fixture.ID)
			}
			for _, field := range fixture.BodyRequired {
				if !slices.Contains(fixture.BodyProps, field) {
					t.Errorf("%s required body field %q is not in body properties", fixture.ID, field)
				}
			}
		} else if len(fixture.BodyProps) != 0 || len(fixture.BodyRequired) != 0 {
			t.Errorf("%s has body fields without a request body", fixture.ID)
		}
		if contractFixtureRateLimitedOperations[fixture.ID] != fixture.RateLimited {
			t.Errorf("%s RateLimited fixture = %v, want %v", fixture.ID, fixture.RateLimited, contractFixtureRateLimitedOperations[fixture.ID])
		}
		for _, ref := range fixture.ResponseRefs {
			if ref != "" && !slices.Contains(contractFixtureComponentSchemas, ref) {
				t.Errorf("%s response reference %q is not in the component schema fixtures", fixture.ID, ref)
			}
		}
	}
	if len(byID) != len(trainOperations) {
		t.Fatalf("operation fixtures have %d entries, trainOperations has %d", len(byID), len(trainOperations))
	}
	for _, declared := range trainOperations {
		descriptor := declared.Descriptor()
		fixture, ok := byID[descriptor.ID]
		if !ok {
			t.Errorf("operation fixture %q is missing", descriptor.ID)
			continue
		}
		if descriptor.Method != fixture.Method {
			t.Errorf("%s fixture method = %s, want %s", descriptor.ID, fixture.Method, descriptor.Method)
		}
		if descriptor.Path != fixture.Path {
			t.Errorf("%s fixture path = %s, want %s", descriptor.ID, fixture.Path, descriptor.Path)
		}
		exported := descriptor.Tool != nil
		if exported != fixture.Exported {
			t.Errorf("%s fixture exported = %v, want %v", descriptor.ID, fixture.Exported, exported)
		}
		if exported {
			if !slices.Equal(descriptor.Tool.Servers, fixture.ToolServers) {
				t.Errorf("%s fixture tool servers = %v, want %v", descriptor.ID, fixture.ToolServers, descriptor.Tool.Servers)
			}
			extension := descriptor.Tool.Extension(descriptor.Method)
			if extension.ReadOnly != fixture.ReadOnly || extension.Destructive != fixture.Destructive || extension.Idempotent != fixture.Idempotent {
				t.Errorf("%s fixture hints = %v/%v/%v, want %v/%v/%v", descriptor.ID, fixture.ReadOnly, fixture.Destructive, fixture.Idempotent, extension.ReadOnly, extension.Destructive, extension.Idempotent)
			}
		} else if len(fixture.ToolServers) != 0 {
			t.Errorf("%s fixture has tool servers despite being unexported", descriptor.ID)
		}
		var declaredStatuses []int
		for _, response := range descriptor.Responses {
			declaredStatuses = append(declaredStatuses, response.Status)
		}
		slices.Sort(declaredStatuses)
		wantDeclared := append([]int(nil), fixture.DeclaredStatuses...)
		slices.Sort(wantDeclared)
		if !slices.Equal(declaredStatuses, wantDeclared) {
			t.Errorf("%s fixture declared statuses = %v, want %v", descriptor.ID, wantDeclared, declaredStatuses)
		}
		if (descriptor.Request != nil) != fixture.HasRequestBody {
			t.Errorf("%s fixture HasRequestBody = %v, want %v", descriptor.ID, fixture.HasRequestBody, descriptor.Request != nil)
		}
		if descriptor.Request != nil && descriptor.Request.Required != fixture.RequestBodyRequired {
			t.Errorf("%s fixture RequestBodyRequired = %v, want %v", descriptor.ID, fixture.RequestBodyRequired, descriptor.Request.Required)
		}
		var pathParams, queryParams []string
		if descriptor.Input != nil {
			pathParams = taggedFieldNames(descriptor.Input, "path")
			queryParams = taggedFieldNames(descriptor.Input, "query")
		}
		slices.Sort(pathParams)
		slices.Sort(queryParams)
		wantPathParams := append([]string(nil), fixture.PathParams...)
		wantQueryParams := append([]string(nil), fixture.QueryParams...)
		slices.Sort(wantPathParams)
		slices.Sort(wantQueryParams)
		if !slices.Equal(pathParams, wantPathParams) {
			t.Errorf("%s fixture path params = %v, want %v", descriptor.ID, wantPathParams, pathParams)
		}
		if !slices.Equal(queryParams, wantQueryParams) {
			t.Errorf("%s fixture query params = %v, want %v", descriptor.ID, wantQueryParams, queryParams)
		}
		var refStatuses []string
		for status := range fixture.ResponseRefs {
			refStatuses = append(refStatuses, status)
		}
		slices.Sort(refStatuses)
		wantRefStatuses := append([]string(nil), fixture.OpenAPIStatuses...)
		if fixture.SuccessSchema == "" {
			wantRefStatuses = slices.DeleteFunc(wantRefStatuses, func(status string) bool { return status == "200" })
		}
		slices.Sort(wantRefStatuses)
		if !slices.Equal(refStatuses, wantRefStatuses) {
			t.Errorf("%s fixture response refs cover statuses %v, want %v", descriptor.ID, refStatuses, wantRefStatuses)
		}
	}

	if len(contractFixtureManifestOrder) != 13 {
		t.Fatalf("manifest order fixture has %d tools, want 13", len(contractFixtureManifestOrder))
	}
	exportedIDs := make([]string, 0, len(contractFixtureOperations))
	for _, fixture := range contractFixtureOperations {
		if fixture.Exported {
			exportedIDs = append(exportedIDs, fixture.ID)
		}
	}
	order := append([]string(nil), contractFixtureManifestOrder...)
	slices.Sort(order)
	slices.Sort(exportedIDs)
	if !slices.Equal(order, exportedIDs) {
		t.Errorf("manifest order fixture = %v, want exported operations %v", order, exportedIDs)
	}
	manifestNames := make(map[string]bool, len(contractFixtureManifestEntries))
	for _, entry := range contractFixtureManifestEntries {
		if manifestNames[entry.Name] {
			t.Errorf("manifest entry fixture %q appears more than once", entry.Name)
		}
		manifestNames[entry.Name] = true
		if slices.Contains(entry.InputRequired, "project") || slices.Contains(entry.OutputRequired, "project") {
			t.Errorf("%s manifest fixture marks project required", entry.Name)
		}
		for _, field := range entry.InputRequired {
			if !slices.Contains(entry.InputProperties, field) {
				t.Errorf("%s input required field %q is not in input properties", entry.Name, field)
			}
		}
		for _, field := range entry.OutputRequired {
			if !slices.Contains(entry.OutputProperties, field) {
				t.Errorf("%s output required field %q is not in output properties", entry.Name, field)
			}
		}
	}
	if len(manifestNames) != 13 {
		t.Fatalf("manifest entry fixtures cover %d tools, want 13", len(manifestNames))
	}
	for _, name := range contractFixtureManifestOrder {
		if !manifestNames[name] {
			t.Errorf("manifest order fixture tool %q has no manifest entry fixture", name)
		}
	}
	for _, fixture := range contractFixtureGoSchemas {
		got := jsonFieldNames(reflect.TypeOf(fixture.Value))
		want := append([]string(nil), fixture.JSONFields...)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s Go schema fixture = %v, want %v", fixture.Name, want, got)
		}
		if slices.Contains(want, "project") {
			t.Errorf("%s Go schema fixture includes project", fixture.Name)
		}
	}
	for _, fixture := range contractFixtureGoBindings {
		got := taggedFieldNames(reflect.TypeOf(fixture.Value), fixture.Tag)
		want := append([]string(nil), fixture.Fields...)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s Go %s tag fixture = %v, want %v", fixture.Name, fixture.Tag, want, got)
		}
	}
	if contractFixtureProjectDescription == "" {
		t.Error("project description fixture is empty")
	}
	checkNeedles(t, "project scope", contractFixtureProjectScopeNeedles)
	checkNeedles(t, "observed_at", contractFixtureObservedAtNeedles)
	for _, needle := range contractFixtureObservedAtNeedles {
		if !slices.Contains(contractFixtureOperationDescriptionNeedles["train.status"], needle) {
			t.Errorf("observed_at needle %q is missing from train.status description fixture", needle)
		}
	}
	for id, needles := range contractFixtureOperationDescriptionNeedles {
		if _, ok := byID[id]; !ok {
			t.Errorf("description needle fixture references unknown operation %q", id)
		}
		checkNeedles(t, id, needles)
	}
	for name, needles := range contractFixtureReportTagDescriptionNeedles {
		if !slices.Contains(contractFixtureComponentSchemas, name) {
			t.Errorf("report tag description fixture references unknown schema %q", name)
		}
		checkNeedles(t, name, needles)
	}
	for _, fixture := range contractFixtureComponentSchemasByType {
		if fixture.Name == "Problem" {
			want := append([]string(nil), contractFixtureProblemFields...)
			slices.Sort(want)
			got := append([]string(nil), fixture.Properties...)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("Problem fixture properties = %v, want %v", got, want)
			}
		}
	}

	for _, fixture := range contractFixtureComponentSchemasByType {
		if len(fixture.RequiredFields) > len(fixture.Properties) {
			t.Errorf("%s fixture required fields exceed properties", fixture.Name)
		}
		for _, field := range fixture.RequiredFields {
			if !slices.Contains(fixture.Properties, field) {
				t.Errorf("%s fixture required field %q is not in properties", fixture.Name, field)
			}
		}
	}
	for _, body := range contractFixtureErrorBodies {
		for _, field := range body.ExtensionFields {
			if slices.Contains(contractFixtureProblemRequired, field) {
				t.Errorf("%s fixture marks extension %q required", body.Name, field)
			}
		}
	}

	raw, err := os.ReadFile("openapi/train.json")
	if err != nil {
		t.Fatalf("reading openapi/train.json: %v", err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("decoding openapi/train.json: %v", err)
	}
	components, _ := document["components"].(map[string]any)
	schemas, _ := components["schemas"].(map[string]any)
	for _, name := range contractFixtureComponentSchemas {
		if _, ok := schemas[name]; !ok {
			t.Errorf("component schema fixture %q is missing from train.json", name)
		}
	}
	submitResponse := schemas["SubmitResponse"].(map[string]any)
	submitResponseProperties, _ := submitResponse["properties"].(map[string]any)
	submitStateSchema, _ := submitResponseProperties["state"].(map[string]any)
	gotSubmitStates := stringSlice(submitStateSchema["enum"])
	slices.Sort(gotSubmitStates)
	wantSubmitStates := append([]string(nil), contractFixtureSubmitStates...)
	slices.Sort(wantSubmitStates)
	if !slices.Equal(gotSubmitStates, wantSubmitStates) {
		t.Errorf("SubmitResponse state fixture = %v, want %v", wantSubmitStates, gotSubmitStates)
	}
	segmentStatus := schemas["SegmentStatus"].(map[string]any)
	segmentProperties, _ := segmentStatus["properties"].(map[string]any)
	segmentStateSchema, _ := segmentProperties["state"].(map[string]any)
	gotSegmentStates := stringSlice(segmentStateSchema["enum"])
	slices.Sort(gotSegmentStates)
	wantSegmentStates := append([]string(nil), contractFixtureSegmentStates...)
	slices.Sort(wantSegmentStates)
	if !slices.Equal(gotSegmentStates, wantSegmentStates) {
		t.Errorf("SegmentStatus state fixture = %v, want %v", wantSegmentStates, gotSegmentStates)
	}
	blockedBySchema, _ := segmentProperties["blocked_by"].(map[string]any)
	if got := stringSlice(blockedBySchema["enum"]); !slices.Equal(got, contractFixtureBlockedByEnum) {
		t.Errorf("SegmentStatus blocked_by fixture = %v, want %v", contractFixtureBlockedByEnum, got)
	}
	segmentResponse := schemas["SegmentResponse"].(map[string]any)
	segmentResponseProperties, _ := segmentResponse["properties"].(map[string]any)
	segmentResponseStateSchema, _ := segmentResponseProperties["state"].(map[string]any)
	gotSegmentResponseStates := stringSlice(segmentResponseStateSchema["enum"])
	slices.Sort(gotSegmentResponseStates)
	wantSegmentResponseStates := append([]string(nil), contractFixtureSegmentResponseState...)
	slices.Sort(wantSegmentResponseStates)
	if !slices.Equal(gotSegmentResponseStates, wantSegmentResponseStates) {
		t.Errorf("SegmentResponse state fixture = %v, want %v", wantSegmentResponseStates, gotSegmentResponseStates)
	}
	segmentResponseRequired := stringSlice(segmentResponse["required"])
	for _, optional := range contractFixtureSegmentOptional {
		if !slices.Contains(keysAny(segmentResponseProperties), optional) {
			t.Errorf("SegmentResponse lacks optional property %q", optional)
		}
		if slices.Contains(segmentResponseRequired, optional) {
			t.Errorf("SegmentResponse marks conditional property %q required", optional)
		}
	}
	segmentVoided := schemas["SegmentVoided"].(map[string]any)
	segmentVoidedRequired := stringSlice(segmentVoided["required"])
	for _, field := range []string{"reason", "reason_detail", "at"} {
		if !slices.Contains(segmentVoidedRequired, field) {
			t.Errorf("SegmentVoided marks %q optional, want required", field)
		}
	}
	segmentVoidedProperties, _ := segmentVoided["properties"].(map[string]any)
	segmentVoidedReason, _ := segmentVoidedProperties["reason"].(map[string]any)
	if got := stringSlice(segmentVoidedReason["enum"]); !slices.Equal(got, contractFixtureSegmentVoidedReasons) {
		t.Errorf("SegmentVoided reason enum fixture = %v, want %v", got, contractFixtureSegmentVoidedReasons)
	}
	for _, name := range contractFixturePublicCursorSchemas {
		properties, _ := schemas[name].(map[string]any)["properties"].(map[string]any)
		if _, ok := properties["cursor"]; ok {
			t.Errorf("%s exposes public cursor property", name)
		}
	}
	submitOperation := operationByID(t, document, "train.submit")
	submitBody, _ := submitOperation["requestBody"].(map[string]any)
	submitSchema := inlineSchemaFromContent(t, submitBody["content"])
	submitBodyProperties, _ := submitSchema["properties"].(map[string]any)
	submitMode, _ := submitBodyProperties["mode"].(map[string]any)
	if got := stringSlice(submitMode["enum"]); !slices.Equal(got, contractFixtureSubmitModeEnum) {
		t.Errorf("train.submit mode enum fixture = %v, want %v", contractFixtureSubmitModeEnum, got)
	}
	for _, fixture := range contractFixtureOperations {
		operation := operationByID(t, document, fixture.ID)
		parameters, _ := operation["parameters"].([]any)
		foundProject := false
		for _, rawParameter := range parameters {
			parameter, _ := rawParameter.(map[string]any)
			if parameter["name"] != "project" || parameter["in"] != "query" {
				continue
			}
			foundProject = true
			if parameter["description"] != contractFixtureProjectDescription {
				t.Errorf("%s project description = %q, want fixture %q", fixture.ID, parameter["description"], contractFixtureProjectDescription)
			}
		}
		if !foundProject {
			t.Errorf("%s has no project query parameter for description fixture", fixture.ID)
		}
	}
	for _, fixture := range contractFixtureComponentSchemasByType {
		rawSchema, ok := schemas[fixture.Name].(map[string]any)
		if !ok {
			t.Errorf("component schema fixture %q is missing from train.json", fixture.Name)
			continue
		}
		properties, _ := rawSchema["properties"].(map[string]any)
		gotProperties := keysAny(properties)
		wantProperties := append([]string(nil), fixture.Properties...)
		slices.Sort(wantProperties)
		if !slices.Equal(gotProperties, wantProperties) {
			t.Errorf("component schema fixture %q properties = %v, want %v", fixture.Name, wantProperties, gotProperties)
		}
		gotRequired := stringSlice(rawSchema["required"])
		slices.Sort(gotRequired)
		wantRequired := append([]string(nil), fixture.RequiredFields...)
		slices.Sort(wantRequired)
		if !slices.Equal(gotRequired, wantRequired) {
			t.Errorf("component schema fixture %q required = %v, want %v", fixture.Name, wantRequired, gotRequired)
		}
	}
	for _, fixture := range contractFixtureOperations {
		operation := operationByID(t, document, fixture.ID)
		if operation["operationId"] != fixture.ID {
			t.Errorf("%s fixture operationId mismatch", fixture.ID)
		}
		responses, _ := operation["responses"].(map[string]any)
		gotStatuses := keysAny(responses)
		wantStatuses := append([]string(nil), fixture.OpenAPIStatuses...)
		slices.Sort(wantStatuses)
		if !slices.Equal(gotStatuses, wantStatuses) {
			t.Errorf("%s fixture OpenAPI statuses = %v, want %v", fixture.ID, wantStatuses, gotStatuses)
		}
		for status, wantRef := range fixture.ResponseRefs {
			rawResponse, ok := responses[status].(map[string]any)
			if !ok {
				t.Errorf("%s committed OpenAPI lacks status %s from fixture", fixture.ID, status)
				continue
			}
			if gotRef := responseSchemaRef(t, rawResponse); gotRef != wantRef {
				t.Errorf("%s committed OpenAPI %s ref = %q, want %q", fixture.ID, status, gotRef, wantRef)
			}
		}
	}
}

func checkNeedles(t *testing.T, name string, needles []string) {
	t.Helper()
	if len(needles) == 0 {
		t.Errorf("%s needle fixture is empty", name)
	}
	seen := make(map[string]bool, len(needles))
	for _, needle := range needles {
		if strings.TrimSpace(needle) == "" {
			t.Errorf("%s needle fixture contains a blank needle", name)
		}
		if seen[needle] {
			t.Errorf("%s needle fixture repeats %q", name, needle)
		}
		seen[needle] = true
	}
}

func checkContractCoverageMatrix() error {
	type entryKey struct {
		file string
		test string
	}
	files := []string{
		"contract_test.go",
		"contract_files_test.go",
		"openapi_test.go",
		"tools_gen_test.go",
		"tools_test.go",
		"spec_test.go",
	}
	matrixKeys := make(map[entryKey]bool, len(contractFixtureCoverageMatrix))
	mirroringAllowed := false
	for _, entry := range contractFixtureCoverageMatrix {
		key := entryKey{file: entry.File, test: entry.Test}
		if matrixKeys[key] {
			return fmt.Errorf("coverage matrix repeats %s %s", entry.File, entry.Test)
		}
		matrixKeys[key] = true
		if !slices.Contains(files, entry.File) {
			return fmt.Errorf("coverage matrix entry %s uses unknown file %q", entry.Test, entry.File)
		}
		switch entry.Layer {
		case contractLayerDeclaration, contractLayerGeneratedConsistency, contractLayerSchemaSemantics:
		default:
			return fmt.Errorf("coverage matrix entry %s has unknown layer %q", entry.Test, entry.Layer)
		}
		if strings.TrimSpace(entry.Assertions) == "" || strings.TrimSpace(entry.Destination) == "" {
			return fmt.Errorf("coverage matrix entry %s lacks assertions or destination", entry.Test)
		}
		if entry.CrossLayerMirroringAllowed {
			mirroringAllowed = true
		}
	}
	if !mirroringAllowed {
		return fmt.Errorf("coverage matrix never marks cross-layer mirroring allowed")
	}
	actualKeys := make(map[entryKey]bool)
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			return fmt.Errorf("reading %s for coverage matrix: %w", file, err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if !strings.HasPrefix(line, "func Test") {
				continue
			}
			name := strings.TrimPrefix(line, "func ")
			if index := strings.IndexByte(name, '('); index >= 0 {
				name = name[:index]
			}
			actualKeys[entryKey{file: file, test: name}] = true
		}
	}
	for key := range actualKeys {
		if !matrixKeys[key] {
			return fmt.Errorf("coverage matrix is missing %s %s", key.file, key.test)
		}
	}
	for key := range matrixKeys {
		if !actualKeys[key] {
			return fmt.Errorf("coverage matrix lists %s %s which is not a test in that file", key.file, key.test)
		}
	}
	return nil
}
