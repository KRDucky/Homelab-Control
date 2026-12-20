# Compose environment analysis

`composeenv` reads an authorized project snapshot, parses unexpanded native
Compose YAML or JSON, and returns environment-specific findings. No Docker
daemon, CLI, host environment lookup, checkout or deployment is involved.
The parser uses compose-go's dotenv and template packages and the YAML v4
node API. It deliberately avoids the Compose project loader's file and
process-environment resolution. The existing composeinfo validators constrain
names and paths. The line-oriented composeinfo editor does not expose unset,
raw and quoted source spans, so this package retains those spans separately.

## Example

~~~go
r := composeenv.Analyze(projectRoot, composeenv.Options{
    Shell: map[string]string{"TAG": "stable"},
    Profiles: []string{"debug"},
    SecretKeys: map[string]bool{"INTERNAL_ID": true},
})
if !r.Valid {
    return errors.New("project environment needs review")
}
tag := r.Interpolation["TAG"]
app := r.Services["app"] // runtime environment, keyed by service name
_ = tag
_ = app
~~~

See ExampleAnalyze and testdata for a runnable project. Inputs must be stable
while analyzing. A caller supplies an authorized directory, explicit shell
values and optionally Images keyed by service name with image ENV defaults.
Supply only shell keys the project is allowed to access. Never use os.Environ.
File names, service names and variable names are public metadata.

## Compatibility

| Area | Supported behavior |
| --- | --- |
| Discovery | Scan nested .env, .env.*, *.env, *.env.* and exact Candidates. Custom paths become active through a reference or explicit input. Template, Interpolation, Service and Raw flags describe roles independently. Files with neither active role are inactive. |
| Project | Nil ComposeFiles selects one conventional compose or docker-compose YAML name and optional conventional override. Multiple matches are ambiguous. Supply explicit root-relative files in merge order to disambiguate. Empty slice means dotenv only. |
| Interpolation inputs | Nil EnvFiles uses root .env if present. Explicit list replaces it. Later files override earlier files. An empty list disables implicit inputs. Shell wins, including empty strings. |
| Syntax | Portable ASCII keys up to 128 characters, optional export, KEY=value, KEY=, bare keys, comments, quoted multiline strings and common double-quoted escapes. Single quotes are literal. Last duplicate wins with diagnostics. Raw service files retain value quotes, comments and dollars. |
| References | String values throughout the file including image, command, ports, labels and volumes. YAML mapping keys are literal. Supports $V, ${V}, -, :-, ?, :?, +, :+ operators, nested operands and $$ escapes. Evaluated distinguishes selected branches. No shell evaluation. |
| Merge | Expand each document before merging. Later service environment keys replace earlier ones. env_file and profile lists accumulate. YAML anchors, aliases and mapping merges have independent expansion limits. Unrelated fields are scanned for references without creating a deployment model. |
| Services | Supply Profiles explicitly or use * for all. Inactive service values are scanned before filtering. Only active services load env_file. Supports scalar/list and path, required and format raw. Missing optional files are informational. |
| Runtime | Explicit environment overrides ordered service env_file values, then image defaults. Bare environment names use the project lookup, otherwise unset. Service file expressions look up project values, explicit service values and sequential file definitions. Shell values do not enter runtime implicitly. |
| Includes | Local scalar paths, lists of includes and single-path objects with optional env_file list. Paths in include declarations are relative to the declaring file. A child project can read its directory .env. Parent interpolation wins. Cycles and service collisions block resolution. |
| Updates | Compare takes three maps of project-relative path to Document for base, local and incoming snapshots. It reports changes to files, assignments and references without values. CompareReferences compares reference counts by source, key and operator across analyzed projects. No merge or write occurs. |

The reference behavior comes from the [Compose interpolation rules](https://docs.docker.com/reference/compose-file/interpolation/),
[service environment declarations](https://docs.docker.com/reference/compose-file/services/#env_file)
and [include specification](https://docs.docker.com/reference/compose-file/include/).
The native differential tests call compose-go directly on in-memory inputs.

## Return contract and editing

Valid means no blocking **environment** finding. An invalid result is partial.
Findings have severity info, warning or error, a stable code and applicable
file, key and one-based starting line. Line zero denotes metadata without a
source line. Missing ordinary variables expand to blank with warnings.
Required failures suppress the user-supplied message. Unused findings cover
effective project definitions in the analyzed scope. Circular-reference
warnings concern sequential dotenv lookups, not recursive shell evaluation.

Interpolation and Services return Value with Text, Set, Sensitive, Source and
Line. Set distinguishes empty from unset. Source is a relative file name,
shell or image. Reveal defaults to false. Built-in key heuristics cover
passwords, tokens, credentials, API/private keys and database URLs. Add exact
SecretKeys or case-insensitive substring SecretPatterns. Sensitivity follows
evaluated substitutions. Heuristics cannot identify every secret. Treat all
inputs and outputs as confidential, including fields with innocuous names.
Never log options, documents, edits, expanded values or upstream errors.

Parse(text, raw) imports content. Definitions returns metadata in source
order. Export(false) omits comments and masks all values. Export(true)
returns the original bytes including comments and line endings.
Propose(Edit{Op: "update", Key: "TAG", Value: "next"}) returns a new
document, a value-free change and an error. Supported operations are add,
update, rename (NewKey) and remove. Literal replacement values are serialized
with escapes in normal mode. Unchanged spans stay byte-identical. Rename
does not rewrite consumers. Duplicate targets and collisions are refused.
Pass the result in Options.Proposed under its relative path to reanalyze
before approval. Parse validates document structure. Analyze checks expression
semantics for active files. Incoming snapshots and proposals never write disk.

## Limits and exclusions

- Maximum 256 KiB per file, 4 MiB aggregate reads, separate 4 MiB budgets
  for expanded output and materialized YAML scalars, 1,024 directory entries,
  256 file reads, depth 12 for directory and include traversal, 32 Compose
  inputs, 64 explicit env files, 4,096 dotenv definitions and references
  each, 32,768 YAML nodes, YAML depth 48 and expression depth 24.
- os.Root confines reads. Skip .git and symlinks, reject parent traversal,
  absolute paths, remote references and unsupported characters. Regular files
  only. Use a trusted root on a stable filesystem. Mount boundaries and hard
  links inside it are part of the caller's authorization boundary.
- No implicit parent-directory or COMPOSE_* discovery, external files,
  multi-document YAML, project_directory, include path arrays, extends,
  custom YAML tags, full schema validation, lifecycle hook resolution,
  CLI run overrides, image inspection or nonportable dotenv key forms.
  Escaping in interpolated quoted strings supports common escapes only.
  Git comparisons are conservative and can flag formatting or comment changes
  as file conflicts. They never infer secret equivalence.

Run from backend with `go test -race -cover ./internal/composeenv` and
`go test -bench . -benchmem ./internal/composeenv`.
