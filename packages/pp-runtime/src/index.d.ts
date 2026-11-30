export type ParserType = "" | "json" | "rss" | "html" | "rsc" | "text";
export type TransportMode = "" | "http" | "browser" | "ardia" | "browse";
export type ErrorClass = "auth_error" | "rate_limited" | "drift" | "blocked" | "usage" | "error";

export interface TrustPolicy {
  allowed_hosts?: string[];
  mutates?: string[];
  read_only?: boolean;
}

export interface AuthConfig {
  strategy?: string;
  env_var?: string;
  op_ref?: string;
  domains?: string[];
  header?: string;
  prefix?: string;
  query_param?: string;
}

export interface ParamSpec {
  type?: string;
  required?: boolean;
  default?: string;
  description?: string;
  strip_regex?: string;
}

export interface FieldRule {
  selector?: string;
  attr?: string;
  regex?: string;
  group?: number;
  path?: string;
  prefix?: string;
  trim?: boolean;
}

export interface ExtractRules {
  item_selector?: string;
  regex?: string;
  rsc_key?: string;
  fields?: Record<string, FieldRule>;
}

export interface StepSpec {
  name?: string;
  driver?: string;
  transport?: TransportMode;
  method?: string;
  url: string;
  headers?: Record<string, string>;
  query?: Record<string, string>;
  body?: string;
  graphql_query?: string;
  persisted_query?: string;
  parser?: ParserType;
  extract?: string;
  extract_rules?: ExtractRules;
  save?: Record<string, string>;
  save_regex?: Record<string, string>;
  optional?: boolean;
}

export interface CommandSpec {
  description?: string;
  driver?: string;
  transport?: TransportMode;
  method?: string;
  url?: string;
  headers?: Record<string, string>;
  query?: Record<string, string>;
  body?: string;
  graphql_query?: string;
  persisted_query?: string;
  parser?: ParserType;
  extract?: string;
  extract_rules?: ExtractRules;
  steps?: StepSpec[];
  compact_fields?: string[];
  params?: Record<string, ParamSpec>;
  mutates?: boolean;
}

export interface Cartridge {
  schema: "pp-cartridge/v1" | "pp-cartridge/v2";
  name: string;
  version: string;
  description?: string;
  homepage?: string;
  domains?: string[];
  transport?: TransportMode;
  trust: TrustPolicy;
  auth?: AuthConfig;
  commands: Record<string, CommandSpec>;
}

export interface TransportRequest {
  url: string;
  method: string;
  headers: Record<string, string>;
  body?: string;
  allowedHosts: string[];
}

export interface TransportResponse {
  status: number;
  body: string;
}

export type TransportFn = (req: TransportRequest) => Promise<TransportResponse>;

export interface ExecuteOptions {
  params?: Record<string, string>;
  compact?: boolean;
  selectFields?: string[];
  limit?: number;
  dryRun?: boolean;
  confirmWrite?: boolean;
  noAutoHeal?: boolean;
  transport?: TransportFn;
  autoHeal?: (cartridge: Cartridge, commandName: string, driftError: ExecError) => Promise<Cartridge | null>;
}

export interface RunResult {
  cartridge: string;
  command: string;
  driver: string;
  dry_run?: boolean;
  http_status?: number;
  latency_ms: number;
  row_count: number;
  auto_healed?: boolean;
  data: unknown;
}

export class ExecError extends Error {
  code: number;
  httpStatus: number;
  errorClass: ErrorClass;
  constructor(opts: { code: number; httpStatus?: number; errorClass: ErrorClass; message: string });
}

export const SCHEMA_V1: "pp-cartridge/v1";
export const SCHEMA_V2: "pp-cartridge/v2";

export function isHostAllowed(hostname: string, allowedHosts: string[]): boolean;
export function isMutatingCommand(cartridge: Cartridge, cmdName: string): boolean;
export function validateCartridge(cartridge: Cartridge): void;
export function extractPath(root: unknown, expr: string): unknown;
export function projectFields(data: unknown, fields: string[]): unknown;
export function parseResponse(rawText: string, parser?: ParserType, rules?: ExtractRules): unknown;
export function executeCartridge(
  cartridge: Cartridge,
  commandName: string,
  options?: ExecuteOptions,
): Promise<RunResult>;
