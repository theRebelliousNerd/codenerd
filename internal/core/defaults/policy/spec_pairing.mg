# Spec Pairing: which section specifies which element, and what has moved since.
# Version: 1.0.0
#
# Inputs are the world scan's measurements (schemas_spec.mg section 35). Go
# reads Markdown and code and measures; every judgment here is derived.

# -----------------------------------------------------------------------------
# Drift, judged from content, per link. A link was confirmed when both sides said
# what spec_confirmed records. The code moved and the spec did not follow: drift.
# The spec moved and the code did not: stale code. Both moved, or neither, is
# neither: Go confirms the pair again when both moved in one scan.
# -----------------------------------------------------------------------------
spec_drift(SpecRef, CodeRef) :-
    spec_link(SpecRef, CodeRef, _, _),
    spec_confirmed(SpecRef, CodeRef, SpecPrint, CodePrint, _),
    spec_section(SpecRef, _, _, SpecPrint),
    spec_element(CodeRef, _, _, _, _, NowPrint),
    NowPrint != CodePrint.

# A legacy code fingerprint cannot be compared to Go's token fingerprint.
# Preserve the prior confirmation and request review even if the spec moved.
# Keep the version marker aligned with codemodel.GoFingerprintV1Prefix.
spec_drift(SpecRef, CodeRef) :-
    spec_link(SpecRef, CodeRef, _, _),
    spec_confirmed(SpecRef, CodeRef, _, CodePrint, _),
    spec_section(SpecRef, _, _, _),
    spec_element(CodeRef, _, _, _, _, NowPrint),
    :string:starts_with(NowPrint, "go1:"),
    !:string:starts_with(CodePrint, "go1:").

# Python retains the same review boundary for its native token version.
# Keep the marker aligned with codemodel.PythonFingerprintV1Prefix.
spec_drift(SpecRef, CodeRef) :-
    spec_link(SpecRef, CodeRef, _, _),
    spec_confirmed(SpecRef, CodeRef, _, CodePrint, _),
    spec_section(SpecRef, _, _, _),
    spec_element(CodeRef, _, _, _, _, NowPrint),
    :string:starts_with(NowPrint, "py1:"),
    !:string:starts_with(CodePrint, "py1:").

# JavaScript-family code also needs review when its token version changes.
# Keep the marker aligned with codemodel.ECMAFingerprintV1Prefix.
spec_drift(SpecRef, CodeRef) :-
    spec_link(SpecRef, CodeRef, _, _),
    spec_confirmed(SpecRef, CodeRef, _, CodePrint, _),
    spec_section(SpecRef, _, _, _),
    spec_element(CodeRef, _, _, _, _, NowPrint),
    :string:starts_with(NowPrint, "ecma1:"),
    !:string:starts_with(CodePrint, "ecma1:").

# Mangle token fingerprints also require review against legacy confirmations.
# Keep the marker aligned with codemodel.MangleFingerprintV1Prefix.
spec_drift(SpecRef, CodeRef) :-
    spec_link(SpecRef, CodeRef, _, _),
    spec_confirmed(SpecRef, CodeRef, _, CodePrint, _),
    spec_section(SpecRef, _, _, _),
    spec_element(CodeRef, _, _, _, _, NowPrint),
    :string:starts_with(NowPrint, "mg1:"),
    !:string:starts_with(CodePrint, "mg1:").

# Older compiled source digests cannot attest to exact source bytes.
# Keep the marker aligned with codemodel.CompiledFingerprintV1Prefix.
spec_drift(SpecRef, CodeRef) :-
    spec_link(SpecRef, CodeRef, _, _),
    spec_confirmed(SpecRef, CodeRef, _, CodePrint, _),
    spec_section(SpecRef, _, _, _),
    spec_element(CodeRef, _, _, _, _, NowPrint),
    :string:starts_with(NowPrint, "compiled1:"),
    !:string:starts_with(CodePrint, "compiled1:").

spec_stale_code(SpecRef, CodeRef) :-
    spec_link(SpecRef, CodeRef, _, _),
    spec_confirmed(SpecRef, CodeRef, SpecPrint, CodePrint, _),
    spec_section(SpecRef, _, _, NowPrint),
    spec_element(CodeRef, _, _, _, _, CodePrint),
    NowPrint != SpecPrint.

spec_drift_since(SpecRef, CodeRef, At) :-
    spec_drift(SpecRef, CodeRef),
    spec_changed_since(SpecRef, CodeRef, /code, At).

spec_stale_since(SpecRef, CodeRef, At) :-
    spec_stale_code(SpecRef, CodeRef),
    spec_changed_since(SpecRef, CodeRef, /spec, At).

# What changed it, when git knows: the latest commit to touch the drifted
# element's file after the link was confirmed (the history is per file).
spec_drift_last_commit(SpecRef, CodeRef, Latest) :-
    spec_drift(SpecRef, CodeRef),
    spec_confirmed(SpecRef, CodeRef, _, _, ConfirmedAt),
    spec_element(CodeRef, _, File, _, _, _),
    git_history(File, _, _, CommitTime, _),
    CommitTime >= ConfirmedAt
    |> do fn:group_by(SpecRef, CodeRef), let Latest = fn:max(CommitTime).

spec_drift_commit(SpecRef, CodeRef, Commit, Latest) :-
    spec_drift_last_commit(SpecRef, CodeRef, Latest),
    spec_element(CodeRef, _, File, _, _, _),
    git_history(File, Commit, _, Latest, _).

# -----------------------------------------------------------------------------
# Dangling: a link with an end that is not in the world any more. A citation of a
# removed element keeps the ref as written, which no spec_element carries.
# -----------------------------------------------------------------------------
spec_element_known(Ref) :- spec_element(Ref, _, _, _, _, _).
spec_section_known(Ref) :- spec_section(Ref, _, _, _).

dangling_spec_link(SpecRef, CodeRef) :-
    spec_link(SpecRef, CodeRef, _, _),
    !spec_element_known(CodeRef).

dangling_spec_link(SpecRef, CodeRef) :-
    spec_link(SpecRef, CodeRef, _, _),
    !spec_section_known(SpecRef).

# -----------------------------------------------------------------------------
# Coverage: the exported declarations of every package a spec reaches.
# -----------------------------------------------------------------------------
spec_linked(CodeRef) :- spec_link(_, CodeRef, _, _).

spec_subject_kind(/function).
spec_subject_kind(/method).
spec_subject_kind(/struct).
spec_subject_kind(/interface).
spec_subject_kind(/type).
spec_subject_kind(/class).

spec_subject(CodeRef, Dir) :-
    spec_element(CodeRef, Dir, _, Kind, /true, _),
    spec_subject_kind(Kind).

# A package is reached when any link ends in one of its elements, a file-level
# citation (its header) included.
spec_package(Dir) :-
    spec_link(_, CodeRef, _, _),
    spec_element(CodeRef, Dir, _, _, _, _).

unspecced_element(CodeRef) :-
    spec_subject(CodeRef, Dir),
    spec_package(Dir),
    !spec_linked(CodeRef).

spec_package_total(Dir, Total) :-
    spec_package(Dir),
    spec_subject(CodeRef, Dir)
    |> do fn:group_by(Dir), let Total = fn:count().

spec_package_has_specced(Dir) :-
    spec_subject(CodeRef, Dir),
    spec_linked(CodeRef).

spec_package_specced(Dir, Specced) :-
    spec_package(Dir),
    spec_subject(CodeRef, Dir),
    spec_linked(CodeRef)
    |> do fn:group_by(Dir), let Specced = fn:count().

spec_package_specced(Dir, 0) :-
    spec_package(Dir),
    !spec_package_has_specced(Dir).

spec_coverage(Dir, Specced, Total) :-
    spec_package_total(Dir, Total),
    spec_package_specced(Dir, Specced).

# -----------------------------------------------------------------------------
# Requirements: obligations stated in Docs/specs/*.mg and .nerd/specs/*.mg,
# checked against the code model. A property of an element that is not there is
# violated, whatever the property.
# -----------------------------------------------------------------------------
requirement_violated(Id, CodeRef, Property) :-
    requires(Id, CodeRef, Property),
    !spec_element_known(CodeRef).

requirement_violated(Id, CodeRef, /exported) :-
    requires(Id, CodeRef, /exported),
    spec_element(CodeRef, _, _, _, /false, _).

requirement_violated(Id, CodeRef, /has_test) :-
    requires(Id, CodeRef, /has_test),
    spec_element_known(CodeRef),
    !spec_element_property(CodeRef, /has_test).

requirement_violated(Id, CodeRef, /has_doc_comment) :-
    requires(Id, CodeRef, /has_doc_comment),
    spec_element_known(CodeRef),
    !spec_element_property(CodeRef, /has_doc_comment).

requirement_violated(Id, CodeRef, /calls) :-
    requires_calls(Id, CodeRef, _),
    !spec_element_known(CodeRef).

requirement_violated(Id, CodeRef, /calls) :-
    requires_calls(Id, CodeRef, Other),
    spec_element_known(CodeRef),
    !spec_element_calls(CodeRef, Other).
