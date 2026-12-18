"""Providers exchanged between the three chained secure-action rules."""

ExecPropertiesInfo = provider(
    doc = "Execution platform properties extracted from a runnable target by exec_properties_aspect.",
    fields = {
        "properties": "dict[str, str] mapping platform property name to value.",
    },
)

CasInputDigestsInfo = provider(
    doc = "CAS digest manifest produced by engflow_upload_inputs (step 1 of the chain).",
    fields = {
        "manifest": "File containing TAB-separated digest lines: HASH/SIZE\\tPATH[\\t# directory|# executable].",
        "tool_executable_path": "Optional string giving the action-relative path of the runnable target's executable.",
        "input_files": "depset of File objects that were hashed/uploaded into CAS.",
    },
)

CasOutputDigestsInfo = provider(
    doc = "CAS output digest manifest produced by engflow_run_with_user_secrets (step 2 of the chain).",
    fields = {
        "manifest": "File containing TAB-separated digest lines emitted by --output-digests-file.",
        "outs": "list[str] of declared output file paths (action-relative).",
        "out_dirs": "list[str] of declared output directory paths (action-relative).",
    },
)

RemoteOutputsDirectoryInfo = provider(
    doc = "Directory provider exposing outputs materialized by engflow_download_outputs (step 3 of the chain).",
    fields = {
        "files": "depset of all materialized output File objects (both files and directory tree artifacts).",
        "outs": "dict[str, File] mapping each declared output file path to its File.",
        "out_dirs": "dict[str, File] mapping each declared output directory path to its directory File.",
        "paths": "list[str] ordered list of all declared output paths.",
    },
)
