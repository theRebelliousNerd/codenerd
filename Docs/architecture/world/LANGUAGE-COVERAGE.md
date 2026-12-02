# CodeDOM and world-model language coverage

## Required behavior

A file listed as structurally supported must expose declarations from its parsed source through the registered `get_elements`, `get_element`, and `find_symbol` tools. A returned declaration must carry a source span and revision. Directory scopes preserve literal dots in directory names. A comment containing a declaration-like phrase cannot introduce a symbol. After a same-size rewrite, rename, or deletion, the next query must reflect the new bytes or the absence of the file.

C, C++, C#, Java, and Rust should share this declaration contract. Each language uses its own grammar. Syntax support alone gives no evidence about a linker target, an overload, a runtime dispatch, or the set of all references to a symbol. Tools must distinguish unavailable coverage from a proven empty reference set.

## Capability matrix

| Files | Declarations available from source | Boundary |
| --- | --- | --- |
| C, including lowercase `.h` | Named functions, variables, typedefs, tags and enumerators | Header classification uses the filename. Preprocessor branches are source candidates. Build flags decide which definitions are active. |
| C++ | C-family declarations plus classes, namespaces, members and overloads | Owner names follow the written declaration. Template instantiation, overload selection and linker resolution require further evidence. |
| C# | Namespaces, types and named members, including members under file-scoped namespaces | Files retain distinct declaration identities. Partial type merging and runtime dispatch are unresolved. |
| Java | Packages, classes, records, enums, interfaces and named members | Source-level nesting and overload identities are available. Classpath resolution and inherited member dispatch are unresolved. |
| Rust | Modules, types, traits, items and named members within impls | The shared CodeDOM reader describes the written declaration. Existing Rust deep-scan observations have their original syntactic scope. Macro expansion and trait dispatch are unresolved. |

Use `get_elements` to obtain the exact `path:key` and revision, `get_element` to read its source, and `find_symbol` to find candidate declarations across files. Duplicate keys within a file receive source-order suffixes such as `#1` and `#2`. Re-read the revision after reordering overloads. These language models expose read operations. Reference-aware edits and cross-file rename require a resolver for the language.

The fast world scan publishes declaration facts with file-scoped identities. Explicit deep scans add source ranges. A change to source bytes invalidates the former deep ranges. Existing Go, Python, JavaScript/JSX, TypeScript/TSX and Mangle paths keep their language-specific operations. The registered-tool regression is `internal/tools/codedom/compiled_languages_test.go`, `TestCompiledLanguageDeclarationsFollowSourceThroughTools`.

Java record headers contribute explicit record component declarations with their
source ranges. Their implicit accessors do not contribute separate declarations.
Overload ordinals distinguish full declaration identities while bare-name
matching compares the underlying name.
The test dependency index preserves file-scoped compiled declaration IDs when
reading the deep world view. Compiled declaration coverage is versioned so
unchanged source can be reindexed when its extraction changes.
The per-turn and open-file CodeElement scopes use the same C, C++, C#, and
Java declaration projection as the world scan. The scope marks the declaration
as viewable and preserves its file-scoped ID. Rust keeps its existing scope
parser and language facts.
Open-file scope reads the selected compiled file. Adjacent files provide no
membership evidence for a C, C++, C#, or Java compilation unit.
The virtual-store element editor honors explicitly declared replacement
capability before writing any source.
The per-turn scope adapter uses parser-owned source ranges and does not retain
a shared file-body cache across callers.
