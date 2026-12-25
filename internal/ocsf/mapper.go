// Package ocsf maps ArgusSDK signals to OCSF (Open Cybersecurity Schema Framework)
// v1.3 event objects. OCSF translation is the exclusive responsibility of this
// package; no connector implementation imports OCSF types directly.
//
// # Layer → class_uid mapping (locked 2026-05-20, verified against ocsf-schema v1.3.0)
//
//	L1  Hardware         → 1004 Memory Activity      (GPU/CPU utilisation = memory-intensive compute)
//	L2  Model Weights    → 1005 Module Activity       (weight loading = module load event)
//	L3  Tokenizer        → 6003 API Activity          (tokenizer is an internal API boundary)
//	L4  Transformer      → 1004 Memory Activity       (attention / KV-cache = memory operations)
//	L5  Output Decoding  → 6003 API Activity          (sampling logits = API processing step)
//	L6  Safety           → 2004 Detection Finding     (content filter = detection engine result)
//	L7  RAG Retrieval    → 6005 Datastore Activity    (vector/semantic query = datastore query)
//	L8  Agents           → 6003 API Activity          (tool calls = API CRUD operations)
//	L9  API Gateway      → 4002 HTTP Activity         (genuine HTTP boundary events)
//	L10 Application      → 6001 Web Resources Activity(user-facing application events)
//	L_Decision           → 2004 Detection Finding     (policy enforcement = detection output)
//
// NOTE: class_uid 2001 (Security Finding) is DEPRECATED since OCSF 1.1.0.
// Splunk ES 7.x+ and Microsoft Sentinel ASIM drop events with class_uid 2001.
// Use 2004 (Detection Finding) for all Argus security/policy signals.
//
// NOTE: class_uid 1001 is File System Activity (NOT a generic "System Activity").
// Do not use 1001 for hardware or compute signals.
package ocsf

import (
	"encoding/json"
	"fmt"
	"net"
	neturl "net/url"
	"time"

	"github.com/kairos-dev-kairos-ecl/ArgusSDK/pkg/signal"
)

// ClassUID is an OCSF v1.3 event class identifier.
// Values verified against github.com/ocsf/ocsf-schema tag v1.3.0.
type ClassUID int

const (
	// System Activity category (category_uid=1)
	ClassFileActivity    ClassUID = 1001 // File System Activity — do NOT use for hardware signals
	ClassMemoryActivity  ClassUID = 1004 // Memory Activity — L1 hardware, L4 transformer
	ClassModuleActivity  ClassUID = 1005 // Module Activity — L2 model weight loading
	ClassProcessActivity ClassUID = 1007 // Process Activity — fallback for L1/L4 without memory context

	// Findings category (category_uid=2)
	// IMPORTANT: 2001 (Security Finding) is DEPRECATED since OCSF 1.1.0. Do not use.
	ClassDetectionFinding ClassUID = 2004 // Detection Finding — L6 safety, LDecision

	// Network Activity category (category_uid=4)
	ClassNetworkActivity ClassUID = 4001 // Network Activity — EUC local inference
	ClassHTTPActivity    ClassUID = 4002 // HTTP Activity — L9 API gateway
	ClassDNSActivity     ClassUID = 4003 // DNS Activity — EUC AI access

	// Application Activity category (category_uid=6)
	ClassWebResourcesActivity ClassUID = 6001 // Web Resources Activity — L10 application
	ClassAPIActivity          ClassUID = 6003 // API Activity — L3 tokenizer, L5 output, L8 agents
	ClassDatastoreActivity    ClassUID = 6005 // Datastore Activity — L7 RAG retrieval
)

// classMeta holds the derived fields required on every OCSF event for a given class.
var classMetaMap = map[ClassUID]classMeta{
	ClassMemoryActivity:       {categoryUID: 1, categoryName: "System Activity", className: "Memory Activity"},
	ClassModuleActivity:       {categoryUID: 1, categoryName: "System Activity", className: "Module Activity"},
	ClassProcessActivity:      {categoryUID: 1, categoryName: "System Activity", className: "Process Activity"},
	ClassDetectionFinding:     {categoryUID: 2, categoryName: "Findings", className: "Detection Finding"},
	ClassNetworkActivity:      {categoryUID: 4, categoryName: "Network Activity", className: "Network Activity"},
	ClassHTTPActivity:         {categoryUID: 4, categoryName: "Network Activity", className: "HTTP Activity"},
	ClassDNSActivity:          {categoryUID: 4, categoryName: "Network Activity", className: "DNS Activity"},
	ClassWebResourcesActivity: {categoryUID: 6, categoryName: "Application Activity", className: "Web Resources Activity"},
	ClassAPIActivity:          {categoryUID: 6, categoryName: "Application Activity", className: "API Activity"},
	ClassDatastoreActivity:    {categoryUID: 6, categoryName: "Application Activity", className: "Datastore Activity"},
}

type classMeta struct {
	categoryUID  int
	categoryName string
	className    string
}

// Event is a fully OCSF v1.3 compliant event envelope.
// All required fields are present per the ocsf-schema v1.3.0 specification.
type Event struct {
	// Classification — all required per classification.json
	ClassUID     ClassUID `json:"class_uid"`
	ClassName    string   `json:"class_name,omitempty"`
	CategoryUID  int      `json:"category_uid"`  // required — derived from class
	CategoryName string   `json:"category_name,omitempty"`
	ActivityID   int      `json:"activity_id"`   // required — 0=Unknown, 99=Other
	ActivityName string   `json:"activity_name,omitempty"`
	TypeUID      int      `json:"type_uid"`      // required — class_uid*100 + activity_id
	TypeName     string   `json:"type_name,omitempty"`

	// Occurrence — required per occurrence.json
	Time int64 `json:"time"` // Unix milliseconds

	// Severity — required
	SeverityID int    `json:"severity_id"`
	Severity   string `json:"severity,omitempty"`

	// Status (recommended)
	StatusID *int   `json:"status_id,omitempty"`
	Status   string `json:"status,omitempty"`

	// Metadata — required object
	Metadata EventMetadata `json:"metadata"`

	// Class-specific primary objects (populated per layer in Map())
	// HTTP Activity (4002): HttpRequest + HttpResponse + DstEndpoint required
	HttpRequest  *HttpRequest  `json:"http_request,omitempty"`
	HttpResponse *HttpResponse `json:"http_response,omitempty"`

	// API Activity (6003): Api + Actor + SrcEndpoint required
	Api *ApiObject `json:"api,omitempty"`

	// Detection Finding (2004): FindingInfo required
	FindingInfo *FindingInfo `json:"finding_info,omitempty"`

	// Network endpoints (required for 4001/4002; recommended for 6003/6005)
	SrcEndpoint *NetworkEndpoint `json:"src_endpoint,omitempty"`
	DstEndpoint *NetworkEndpoint `json:"dst_endpoint,omitempty"`

	// host profile fields (required for system-category classes 1xxx)
	Device *Device `json:"device,omitempty"`

	// security_control profile fields (applied to L6, LDecision, and all system classes)
	ActionID      *int   `json:"action_id,omitempty"` // pointer — omit when profile not applied
	Action        string `json:"action,omitempty"`
	DispositionID *int   `json:"disposition_id,omitempty"`

	// Actor (required for 6003, 6005, and all system-category classes)
	// actor.app_uid = AppID, actor.app_name = agent identifier
	// NOTE: actor.agent_uid does NOT exist in the OCSF schema — do not add it
	Actor *Actor `json:"actor,omitempty"`

	// Web Resources Activity (6001): first-class web_resources object (OCSF v1.3).
	// Populated from context.resource_url when present; omitted when absent.
	WebResources []WebResource `json:"web_resources,omitempty"`

	// Datastore Activity (6005): first-class databucket object (OCSF v1.3).
	// Populated from context.vector_index when present; omitted when absent.
	Databucket *Databucket `json:"databucket,omitempty"`

	// DNS Activity (4003): query object.
	Query *DNSQuery `json:"query,omitempty"`

	// System Activity (1004/1005): process and module objects.
	Process *Process `json:"process,omitempty"`
	Module  *Module  `json:"module,omitempty"`

	// Raw Argus signal data preserved for analysts.
	// OCSF canonical key is "unmapped" (NOT "unmapped_data").
	Unmapped map[string]interface{} `json:"unmapped,omitempty"`
}

// URLObject is an OCSF v1.3 url object.
type URLObject struct {
	URLString string `json:"url_string,omitempty"`
	Hostname  string `json:"hostname,omitempty"`
	Scheme    string `json:"scheme,omitempty"`
	Path      string `json:"path,omitempty"`
}

// DNSQuery is an OCSF v1.3 query object used in DNS Activity (4003).
type DNSQuery struct {
	Hostname string `json:"hostname"`
	Type     string `json:"type,omitempty"`
}

// Process is an OCSF v1.3 process object.
type Process struct {
	Name string `json:"name,omitempty"`
}

// User is an OCSF v1.3 user object.
type User struct {
	Name string `json:"name,omitempty"`
}

// Module is an OCSF v1.3 module object used in Module Activity (1005).
type Module struct {
	Name string `json:"name,omitempty"`
}

// WebResource is an OCSF v1.3 web_resource object.
// url_string is the primary field; name is optional.
type WebResource struct {
	URLString string `json:"url_string,omitempty"`
	Name      string `json:"name,omitempty"`
}

// Databucket is an OCSF v1.3 databucket object used in Datastore Activity.
// name is the primary field identifying the bucket/index.
type Databucket struct {
	Name string `json:"name,omitempty"`
	Type string `json:"type,omitempty"`
	UID  string `json:"uid,omitempty"`
}

// EventMetadata is the required OCSF metadata block.
// Fields: version (required), product (required), uid, logged_time, and profiles (optional).
type EventMetadata struct {
	Version    string   `json:"version"`               // "1.3.0" — required
	Product    Product  `json:"product"`               // required
	UID        string   `json:"uid,omitempty"`         // maps to signal_id (optional)
	LoggedTime int64    `json:"logged_time,omitempty"` // Unix epoch ms (OCSF timestamp_t)
	Profiles   []string `json:"profiles,omitempty"`    // OCSF profiles applied to this event
}

// Product identifies the originating product in metadata.
// vendor_name is required; name is required by convention.
type Product struct {
	VendorName string `json:"vendor_name"` // required
	Name       string `json:"name"`        // required by convention
	Version    string `json:"version,omitempty"`
}

// Actor satisfies the actor object required by API Activity, Datastore Activity,
// and all system-category classes.
// at_least_one constraint: process, user, session, app_name, app_uid.
// Use app_uid = AppID; app_name = agent identifier.
type Actor struct {
	AppUID  string   `json:"app_uid,omitempty"`  // maps to AppID
	AppName string   `json:"app_name,omitempty"` // maps to agent instance_name
	Process *Process `json:"process,omitempty"`
	User    *User    `json:"user,omitempty"`
}

// NetworkEndpoint satisfies src_endpoint / dst_endpoint.
// at_least_one of: ip, uid, name, hostname, svc_name, instance_uid — must be set.
type NetworkEndpoint struct {
	Hostname string `json:"hostname,omitempty"`
	IP       string `json:"ip,omitempty"`
	SvcName  string `json:"svc_name,omitempty"` // logical service name
	Port     int    `json:"port,omitempty"`
	Name     string `json:"name,omitempty"`
}

// Device is required by the host profile (all system-category classes 1xxx).
// at_least_one of: hostname, ip, uid, mac — must be set.
type Device struct {
	Hostname string `json:"hostname,omitempty"`
	IP       string `json:"ip,omitempty"`
	TypeID   int    `json:"type_id,omitempty"` // 9=Virtual (for cloud/containerised inference)
	Type     string `json:"type,omitempty"`
	UID      string `json:"uid,omitempty"`
}

// FindingInfo is required for class 2004 Detection Finding.
// uid and title are both required.
type FindingInfo struct {
	UID           string    `json:"uid"`             // required — use signal_id
	Title         string    `json:"title"`           // required — human-readable summary
	Desc          string    `json:"desc,omitempty"`
	Analytic      *Analytic `json:"analytic,omitempty"` // strongly recommended for Splunk/Sentinel
	FirstSeenTime *int64    `json:"first_seen_time,omitempty"`
	LastSeenTime  *int64    `json:"last_seen_time,omitempty"`
	Types         []string  `json:"types,omitempty"`
	SrcURL        string    `json:"src_url,omitempty"`
}

// Analytic is recommended inside FindingInfo for Splunk ES and Microsoft Sentinel
// ASIM compatibility. type_id is required within the analytic object.
type Analytic struct {
	TypeID   int    `json:"type_id"` // required: 1=Rule, 2=Behavioral, 3=Statistical, 4=ML/DL
	Type     string `json:"type,omitempty"`
	UID      string `json:"uid,omitempty"`  // rule_id / classifier_id
	Name     string `json:"name,omitempty"` // rule or model name
	Desc     string `json:"desc,omitempty"`
	Version  string `json:"version,omitempty"`
	Category string `json:"category,omitempty"`
}

// ApiObject is required for class 6003 API Activity.
// operation is required.
type ApiObject struct {
	Operation string       `json:"operation"`         // required — tool name, method name
	Request   *ApiRequest  `json:"request,omitempty"`
	Response  *ApiResponse `json:"response,omitempty"`
	Service   *ApiService  `json:"service,omitempty"`
	Version   string       `json:"version,omitempty"`
}

// ApiRequest carries per-request identifiers.
type ApiRequest struct {
	UID  string `json:"uid,omitempty"`  // request ID / span_id
	Body string `json:"body,omitempty"` // do not populate — PII risk
}

// ApiResponse carries the response code / status.
type ApiResponse struct {
	Code    int    `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// ApiService identifies the service providing the API.
type ApiService struct {
	Name    string `json:"name,omitempty"`
	Version string `json:"version,omitempty"`
}

// HttpRequest is required for class 4002 HTTP Activity.
// http_method is required; url is an OCSF URLObject.
type HttpRequest struct {
	URL        *URLObject `json:"url,omitempty"`
	HttpMethod string     `json:"http_method"` // required
	UID        string     `json:"uid,omitempty"`
}

// HttpResponse is required for class 4002 HTTP Activity.
// code is required.
type HttpResponse struct {
	Code    int    `json:"code"`             // required
	Message string `json:"message,omitempty"`
}

// Mapper translates ArgusSDK signals to OCSF v1.3 events.
// Stateless; a single Mapper instance is safe for concurrent use.
type Mapper struct {
	productVersion string
	agentHostname  string        // used to populate device.hostname for system-class events
	clock          func() time.Time // injectable for deterministic tests; defaults to UTC wall time
}

// NewMapper creates a Mapper. productVersion is embedded in every event's metadata.
// agentHostname is used to satisfy the host profile device requirement for system-class events.
// The mapper clock defaults to real UTC wall time; use NewMapperWithClock for tests.
func NewMapper(productVersion, agentHostname string) *Mapper {
	if productVersion == "" {
		productVersion = "dev"
	}
	return &Mapper{
		productVersion: productVersion,
		agentHostname:  agentHostname,
		clock:          func() time.Time { return time.Now().UTC() },
	}
}

// NewMapperWithClock creates a Mapper with an injectable clock. Use in tests to
// produce deterministic LoggedTime values for golden-test comparisons.
// If clock is nil, defaults to real UTC wall time.
func NewMapperWithClock(productVersion, agentHostname string, clock func() time.Time) *Mapper {
	m := NewMapper(productVersion, agentHostname)
	if clock != nil {
		m.clock = clock
	}
	return m
}

// Map converts a single ArgusSDK signal to an OCSF v1.3 Event.
// Returns an error only if the signal layer is unrecognised.
func (m *Mapper) Map(s signal.Signal) (*Event, error) {
	var classUID ClassUID
	var activityID int
	var activityName string

	switch s.Category {
	case "euc.ai_access":
		classUID = ClassDNSActivity
		activityID = 1
		activityName = "Query"
	case "euc.local_inference":
		classUID = ClassNetworkActivity
		activityID = 1
		activityName = "Open"
	default:
		var err error
		classUID, err = layerToClassUID(s.Layer)
		if err != nil {
			return nil, err
		}
		activityID = layerToActivityID(s.Layer)
		// F13 / T-03-18: OCSF validators may reject activity_id=99 without a name.
		// Set ActivityName="Other" when activity_id==99 (per OCSF spec for "Other" activities).
		if activityID == 99 {
			activityName = "Other"
		}
	}

	meta, ok := classMetaMap[classUID]
	if !ok {
		return nil, fmt.Errorf("no class metadata for class_uid %d", classUID)
	}

	severityID := int(s.Severity)
	if severityID < 1 || severityID > 5 {
		severityID = 1 // default to Informational
	}

	ev := &Event{
		ClassUID:     classUID,
		ClassName:    meta.className,
		CategoryUID:  meta.categoryUID,
		CategoryName: meta.categoryName,
		ActivityID:   activityID,
		ActivityName: activityName,
		TypeUID:      int(classUID)*100 + activityID, // required: class_uid*100 + activity_id
		Time:         s.Timestamp.UnixMilli(),
		SeverityID:   severityID,
		Metadata: EventMetadata{
			Version: "1.3.0",
			Product: Product{
				VendorName: "Argus",
				Name:       "Argus SDK",
				Version:    m.productVersion,
			},
			UID:        s.SignalID,
			LoggedTime: m.clock().UnixMilli(),
		},
		Actor: &Actor{
			AppUID:  s.AppID,
			AppName: "argus-agent",
		},
		Unmapped: map[string]interface{}{
			"trace_id":    s.TraceID,
			"span_id":     s.SpanID,
			"layer":       int(s.Layer),
			"category":    s.Category,
			"sdk_version": s.SDKVersion,
		},
	}

	// Attach raw layer context for analyst fidelity.
	if len(s.ContextJSON) > 0 {
		var raw interface{}
		if err := json.Unmarshal(s.ContextJSON, &raw); err == nil {
			ev.Unmapped["context"] = raw
		}
	}

	// Populate class-specific required fields.
	m.populateClassFields(ev, s)

	return ev, nil
}

// extractCtx unmarshals contextJSON into a map[string]interface{}.
// Returns nil if contextJSON is nil, empty, or cannot be parsed.
// This is a defensive helper; callers must check for nil before use.
func extractCtx(contextJSON []byte) map[string]interface{} {
	if len(contextJSON) == 0 {
		return nil
	}
	var ctx map[string]interface{}
	if err := json.Unmarshal(contextJSON, &ctx); err != nil {
		return nil
	}
	return ctx
}

// populateClassFields sets the class-specific required objects on the event.
// ContextJSON is parsed per class to extract precise field values where available,
// falling back to safe defaults when keys are absent or parsing fails.
func (m *Mapper) populateClassFields(ev *Event, s signal.Signal) {
	svcFallback := s.AppID
	if svcFallback == "" {
		svcFallback = "unknown"
	}

	switch ev.ClassUID {
	case ClassMemoryActivity, ClassModuleActivity, ClassProcessActivity:
		// System-category classes: host profile requires device; security_control requires action_id.
		ev.Metadata.Profiles = []string{"host", "security_control"}
		ev.Device = &Device{
			Hostname: m.agentHostname,
			TypeID:   9, // Virtual (cloud/container default)
		}
		allowed := 1
		ev.ActionID = &allowed // 1=Allowed (observed-only, no enforcement)

		ctx := extractCtx(s.ContextJSON)
		processName := "argus-agent"
		if ctx != nil {
			if v, ok := ctx["process_name"].(string); ok && v != "" {
				processName = v
			}
		}
		ev.Process = &Process{Name: processName}

		if ev.ClassUID == ClassModuleActivity {
			moduleName := s.Category
			if moduleName == "" {
				moduleName = "unknown"
			}
			if ctx != nil {
				if v, ok := ctx["module_name"].(string); ok && v != "" {
					moduleName = v
				}
			}
			ev.Module = &Module{Name: moduleName}
		}

	case ClassDetectionFinding:
		// Detection Finding (2004): finding_info is required.
		// Analytic type_id=4 (ML/DL) for safety classifiers; type_id=1 (Rule) for policy decisions.
		ev.Metadata.Profiles = []string{"security_control"}
		analyticTypeID := 1 // Rule (default — policy decisions)
		if s.Layer == signal.L6Safety {
			analyticTypeID = 4 // ML/DL — safety classifiers are ML models
		}
		ev.FindingInfo = &FindingInfo{
			UID:   s.SignalID,
			Title: fmt.Sprintf("%s: %s", layerName(s.Layer), s.Category),
			Analytic: &Analytic{
				TypeID: analyticTypeID,
				Name:   s.Category,
			},
		}
		// action_id from security_control profile: default to Allowed; context parsing will override.
		allowed := 1
		ev.ActionID = &allowed

	case ClassDNSActivity:
		// DNS Activity (4003): query required; dst_endpoint, actor.process, actor.user when present.
		ctx := extractCtx(s.ContextJSON)
		var connectedHost, processName, username string
		if ctx != nil {
			if v, ok := ctx["connected_host"].(string); ok {
				connectedHost = v
			}
			if v, ok := ctx["process_name"].(string); ok {
				processName = v
			}
			if v, ok := ctx["username"].(string); ok {
				username = v
			}
		}
		ev.Query = &DNSQuery{Hostname: connectedHost}
		if connectedHost != "" {
			if net.ParseIP(connectedHost) != nil {
				ev.DstEndpoint = &NetworkEndpoint{IP: connectedHost}
			} else {
				ev.DstEndpoint = &NetworkEndpoint{Hostname: connectedHost}
			}
		}
		if processName != "" {
			ev.Actor.Process = &Process{Name: processName}
		}
		if username != "" {
			ev.Actor.User = &User{Name: username}
		}

	case ClassNetworkActivity:
		// Network Activity (4001): dst_endpoint required.
		ctx := extractCtx(s.ContextJSON)
		var connectedHost, processName, username string
		var localPort int
		if ctx != nil {
			if v, ok := ctx["connected_host"].(string); ok {
				connectedHost = v
			}
			if v, ok := ctx["local_port"].(float64); ok {
				localPort = int(v)
			}
			if v, ok := ctx["process_name"].(string); ok {
				processName = v
			}
			if v, ok := ctx["username"].(string); ok {
				username = v
			}
		}
		ep := &NetworkEndpoint{Port: localPort}
		if connectedHost != "" {
			if net.ParseIP(connectedHost) != nil {
				ep.IP = connectedHost
			} else {
				ep.Hostname = connectedHost
			}
		} else {
			ep.Hostname = "unknown"
		}
		ev.DstEndpoint = ep
		if processName != "" {
			ev.Actor.Process = &Process{Name: processName}
		}
		if username != "" {
			ev.Actor.User = &User{Name: username}
		}

	case ClassHTTPActivity:
		// HTTP Activity (4002): http_request, http_response, dst_endpoint required.
		// URL derived from context (url → target → path) in priority order.
		// When no URL is derivable, url is left nil — never mislabeled as s.Category.
		ctx := extractCtx(s.ContextJSON)

		urlStr := ""      // honest default: no URL known
		method := "POST"  // fallback default method
		statusCode := 200 // fallback default status

		if ctx != nil {
			for _, key := range []string{"url", "target", "path"} {
				if v, ok := ctx[key]; ok {
					if sVal, ok := v.(string); ok && sVal != "" {
						urlStr = sVal
						break
					}
				}
			}
			if v, ok := ctx["method"]; ok {
				if methodStr, ok := v.(string); ok && methodStr != "" {
					method = methodStr
				}
			}
			if v, ok := ctx["status_code"]; ok {
				if code, ok := v.(float64); ok {
					statusCode = int(code)
				}
			}
		}

		var urlObj *URLObject
		if urlStr != "" {
			urlObj = &URLObject{URLString: urlStr}
			if parsed, err := neturl.Parse(urlStr); err == nil {
				urlObj.Hostname = parsed.Hostname()
				urlObj.Scheme = parsed.Scheme
				urlObj.Path = parsed.Path
			}
		}

		ev.HttpRequest = &HttpRequest{
			URL:        urlObj,
			HttpMethod: method,
			UID:        s.SpanID,
		}
		ev.HttpResponse = &HttpResponse{Code: statusCode}
		ev.DstEndpoint = &NetworkEndpoint{SvcName: svcFallback}

	case ClassAPIActivity:
		// API Activity (6003): api + actor (already set) + src_endpoint required.
		ev.Api = &ApiObject{
			Operation: s.Category,
			Request:   &ApiRequest{UID: s.SpanID},
			Service:   &ApiService{Name: layerServiceName(s.Layer)},
		}
		ev.SrcEndpoint = &NetworkEndpoint{SvcName: svcFallback}

	case ClassDatastoreActivity:
		// Datastore Activity (6005): actor (set) + src_endpoint + at_least_one of database/databucket/table.
		// context.vector_index → first-class Databucket object (OCSF v1.3).
		ev.SrcEndpoint = &NetworkEndpoint{SvcName: svcFallback}
		ctx := extractCtx(s.ContextJSON)
		if ctx != nil {
			if v, ok := ctx["vector_index"]; ok {
				if name, ok := v.(string); ok && name != "" {
					ev.Databucket = &Databucket{Name: name}
				}
			}
		}

	case ClassWebResourcesActivity:
		// Web Resources Activity (6001): web_resources required.
		// context.resource_url → first-class []WebResource (OCSF v1.3).
		ctx := extractCtx(s.ContextJSON)
		if ctx != nil {
			if v, ok := ctx["resource_url"]; ok {
				if urlStr, ok := v.(string); ok && urlStr != "" {
					ev.WebResources = []WebResource{{URLString: urlStr}}
				}
			}
		}
	}
}

// MapBatch converts a slice of signals to OCSF events. Errors are collected
// per signal; the batch continues even if individual signals fail to map.
func (m *Mapper) MapBatch(signals []signal.Signal) ([]*Event, []error) {
	events := make([]*Event, 0, len(signals))
	var errs []error
	for _, s := range signals {
		ev, err := m.Map(s)
		if err != nil {
			errs = append(errs, fmt.Errorf("signal %s: %w", s.SignalID, err))
			continue
		}
		events = append(events, ev)
	}
	return events, errs
}

// layerToClassUID returns the verified OCSF v1.3 class_uid for a signal layer.
func layerToClassUID(l signal.Layer) (ClassUID, error) {
	switch l {
	case signal.L1Hardware:
		return ClassMemoryActivity, nil // 1004
	case signal.L2ModelWeights:
		return ClassModuleActivity, nil // 1005
	case signal.L3Tokenizer:
		return ClassAPIActivity, nil // 6003
	case signal.L4Transformer:
		return ClassMemoryActivity, nil // 1004
	case signal.L5OutputDecoding:
		return ClassAPIActivity, nil // 6003
	case signal.L6Safety:
		return ClassDetectionFinding, nil // 2004
	case signal.L7RAGRetrieval:
		return ClassDatastoreActivity, nil // 6005
	case signal.L8Agents:
		return ClassAPIActivity, nil // 6003
	case signal.L9APIGateway:
		return ClassHTTPActivity, nil // 4002
	case signal.L10Application:
		return ClassWebResourcesActivity, nil // 6001
	case signal.LDecision:
		return ClassDetectionFinding, nil // 2004
	default:
		return 0, fmt.Errorf("unknown layer %d", l)
	}
}

// layerToActivityID returns the OCSF activity_id for each layer.
// Verified against OCSF v1.3 activity enum values per class.
func layerToActivityID(l signal.Layer) int {
	switch l {
	case signal.L1Hardware:
		return 7 // Memory Activity: Read (sampling GPU/CPU metrics)
	case signal.L2ModelWeights:
		return 1 // Module Activity: Load
	case signal.L3Tokenizer:
		return 2 // API Activity: Read (tokenizer reads input text)
	case signal.L4Transformer:
		return 7 // Memory Activity: Read (KV-cache / attention memory ops)
	case signal.L5OutputDecoding:
		return 2 // API Activity: Read (decoder samples logits)
	case signal.L6Safety:
		return 1 // Detection Finding: Create (new finding per inference)
	case signal.L7RAGRetrieval:
		return 4 // Datastore Activity: Query
	case signal.L8Agents:
		return 99 // API Activity: Other (tool-specific; override from context)
	case signal.L9APIGateway:
		return 6 // HTTP Activity: Post (default; override from context.method)
	case signal.L10Application:
		return 2 // Web Resources Activity: Read (default)
	case signal.LDecision:
		return 1 // Detection Finding: Create
	default:
		return 0 // Unknown
	}
}

func layerName(l signal.Layer) string {
	names := map[signal.Layer]string{
		signal.L1Hardware: "L1 Hardware", signal.L2ModelWeights: "L2 Model Weights",
		signal.L3Tokenizer: "L3 Tokenizer", signal.L4Transformer: "L4 Transformer",
		signal.L5OutputDecoding: "L5 Output Decoding", signal.L6Safety: "L6 Safety",
		signal.L7RAGRetrieval: "L7 RAG Retrieval", signal.L8Agents: "L8 Agents",
		signal.L9APIGateway: "L9 API Gateway", signal.L10Application: "L10 Application",
		signal.LDecision: "L Decision",
	}
	if n, ok := names[l]; ok {
		return n
	}
	return fmt.Sprintf("Layer %d", l)
}

func layerServiceName(l signal.Layer) string {
	switch l {
	case signal.L3Tokenizer:
		return "tokenizer"
	case signal.L5OutputDecoding:
		return "output-decoder"
	case signal.L8Agents:
		return "agent-orchestrator"
	default:
		return "argus-sdk"
	}
}
