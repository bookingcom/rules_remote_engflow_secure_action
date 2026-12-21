"""Analysis tests for the 3-rule chained secure-action workflow."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")
load(
    "//remote_engflow_secure_action:defs.bzl",
    "CasInputDigestsInfo",
    "CasOutputDigestsInfo",
    "ExecPropertiesInfo",
    "RemoteOutputsDirectoryInfo",
    "remote_engflow_secure_action",
)

def _find_action(actions, mnemonic):
    for a in actions:
        if a.mnemonic == mnemonic:
            return a
    return None

def _upload_inputs_test_impl(ctx):
    env = analysistest.begin(ctx)
    target = analysistest.target_under_test(env)

    asserts.true(env, CasInputDigestsInfo in target, "Expected CasInputDigestsInfo provider")
    asserts.true(env, ExecPropertiesInfo in target, "Expected ExecPropertiesInfo forwarded from tool")
    asserts.equals(
        env,
        {"Pool": "secure-pool", "OSFamily": "Linux"},
        target[ExecPropertiesInfo].properties,
        "Aspect must extract exec_properties from the runnable target",
    )

    action = _find_action(target.actions, "EngflowUploadInputs")
    asserts.true(env, action != None, "Expected EngflowUploadInputs action")
    asserts.true(
        env,
        "grpcs://engflow.example.com:443" in action.argv,
        "Expected cluster_url in upload action argv: %r" % (action.argv,),
    )
    asserts.true(
        env,
        "file" in action.argv and "symlink" in action.argv,
        "Expected explicit entry kinds ('file', 'symlink') in upload action argv: %r" % (action.argv,),
    )
    return analysistest.end(env)

_EXTRA_TOOLCHAIN = {
    "//command_line_option:extra_toolchains": ["//remote_engflow_secure_action/tests:mock_toolchain"],
    str(Label("//remote_engflow_secure_action:cluster_url")): "grpcs://engflow.example.com:443",
}

_upload_inputs_test = analysistest.make(
    _upload_inputs_test_impl,
    config_settings = _EXTRA_TOOLCHAIN,
)

def _run_with_user_secrets_test_impl(ctx):
    env = analysistest.begin(ctx)
    target = analysistest.target_under_test(env)

    asserts.true(env, CasOutputDigestsInfo in target, "Expected CasOutputDigestsInfo provider")
    out_info = target[CasOutputDigestsInfo]
    asserts.equals(env, ["_main/remote_engflow_secure_action/tests/result.txt"], out_info.outs)
    asserts.equals(env, ["_main/remote_engflow_secure_action/tests/result_dir"], out_info.out_dirs)

    action = _find_action(target.actions, "EngflowRunWithUserSecrets")
    asserts.true(env, action != None, "Expected EngflowRunWithUserSecrets action")

    argv = action.argv
    asserts.equals(env, "run", argv[1], "Expected 'run' subcommand as argv[1]: %r" % (argv,))
    asserts.false(
        env,
        "--do-not-cache" in argv,
        "do_not_cache must default to False so the remote action is cached by default: %r" % (argv,),
    )
    asserts.true(
        env,
        "--user-secrets=~/.rules_remote_engflow_secure_action.json" in argv,
        "Default user_secrets_file must be passed verbatim without expansion: %r" % (argv,),
    )
    asserts.true(
        env,
        any([a.startswith("--input-digests-file=") for a in argv]),
        "Expected --input-digests-file= flag: %r" % (argv,),
    )
    asserts.true(
        env,
        "--platform=OSFamily=Linux" in argv and "--platform=Pool=secure-pool" in argv,
        "exec_properties from aspect must appear as --platform flags: %r" % (argv,),
    )
    asserts.true(
        env,
        "--user-secret-name=API_TOKEN" in argv and "--user-secret-name=DB_PASS" in argv,
        "user_secrets must appear as --user-secret-name flags: %r" % (argv,),
    )
    asserts.true(
        env,
        "--output-digest=_main/remote_engflow_secure_action/tests/result.txt" in argv and
        "--output-digest=_main/remote_engflow_secure_action/tests/result_dir" in argv,
        "outputs must be declared with runfiles-style --output-digest: %r" % (argv,),
    )
    asserts.true(
        env,
        "--out=_main/remote_engflow_secure_action/tests/result.txt" in argv,
        "$(rlocationpath :result.txt) must expand to <workspace>/<package>/<name>: %r" % (argv,),
    )
    asserts.true(
        env,
        "--outdir=remote_engflow_secure_action/tests/result_dir" in argv,
        "$(rootpath :result_dir) must expand to <package>/<name>: %r" % (argv,),
    )
    for a in argv:
        asserts.false(
            env,
            a.startswith("--output="),
            "Step 2 must not pass --output= (must not download outputs locally): %r" % (a,),
        )

    # Secrets store must never be added as an action input.
    for f in action.inputs.to_list():
        asserts.false(
            env,
            "rules_remote_engflow_secure_action.json" in f.path,
            "Secrets store must never be a Bazel action input: %s" % f.path,
        )

    return analysistest.end(env)

_run_with_user_secrets_test = analysistest.make(
    _run_with_user_secrets_test_impl,
    config_settings = _EXTRA_TOOLCHAIN,
)

def _run_with_custom_flags_test_impl(ctx):
    env = analysistest.begin(ctx)
    target = analysistest.target_under_test(env)
    action = _find_action(target.actions, "EngflowRunWithUserSecrets")
    asserts.true(env, action != None, "Expected EngflowRunWithUserSecrets action")
    argv = action.argv
    asserts.true(
        env,
        "--user-secrets=~/custom/secrets.json" in argv,
        "Custom user_secrets_file flag must be passed verbatim: %r" % (argv,),
    )
    asserts.true(
        env,
        "--auth-config=~/custom/auth.json" in argv,
        "Custom auth_config_file flag must be passed verbatim: %r" % (argv,),
    )
    return analysistest.end(env)

_run_with_custom_flags_test = analysistest.make(
    _run_with_custom_flags_test_impl,
    config_settings = {
        "//command_line_option:extra_toolchains": ["//remote_engflow_secure_action/tests:mock_toolchain"],
        str(Label("//remote_engflow_secure_action:cluster_url")): "grpcs://engflow.example.com:443",
        str(Label("//remote_engflow_secure_action:user_secrets_file")): "~/custom/secrets.json",
        str(Label("//remote_engflow_secure_action:auth_config_file")): "~/custom/auth.json",
    },
)

def _download_outputs_test_impl(ctx):
    env = analysistest.begin(ctx)
    target = analysistest.target_under_test(env)

    asserts.true(env, RemoteOutputsDirectoryInfo in target, "Expected RemoteOutputsDirectoryInfo provider")
    dir_info = target[RemoteOutputsDirectoryInfo]
    asserts.equals(
        env,
        [
            "_main/remote_engflow_secure_action/tests/result.txt",
            "_main/remote_engflow_secure_action/tests/result_dir",
        ],
        dir_info.paths,
    )
    asserts.true(
        env,
        "_main/remote_engflow_secure_action/tests/result.txt" in dir_info.outs,
        "Expected runfiles-style result.txt in outs map: %r" % (dir_info.outs,),
    )
    asserts.true(
        env,
        "_main/remote_engflow_secure_action/tests/result_dir" in dir_info.out_dirs,
        "Expected runfiles-style result_dir in out_dirs map: %r" % (dir_info.out_dirs,),
    )

    action = _find_action(target.actions, "EngflowDownloadOutputs")
    asserts.true(env, action != None, "Expected EngflowDownloadOutputs action")
    asserts.true(
        env,
        "grpcs://engflow.example.com:443" in action.argv,
        "Expected cluster_url in download action argv: %r" % (action.argv,),
    )
    return analysistest.end(env)

_download_outputs_test = analysistest.make(
    _download_outputs_test_impl,
    config_settings = _EXTRA_TOOLCHAIN,
)

def secure_action_test_suite(name):
    """Instantiates the sample chain and its analysis tests.

    Args:
      name: Name of the test suite target.
    """
    remote_engflow_secure_action(
        name = "sample_action",
        tool = ":sample_tool",
        srcs = ["mock_input.txt", ":sample_symlink"],
        outs = ["result.txt"],
        out_dirs = ["result_dir"],
        args = [
            "--flag",
            "--out=$(rlocationpath :result.txt)",
            "--outdir=$(rootpath :result_dir)",
        ],
        env = {"MODE": "prod"},
        user_secrets = ["API_TOKEN", "DB_PASS"],
        tags = ["manual"],
    )

    _upload_inputs_test(
        name = "upload_inputs_test",
        target_under_test = ":sample_action_upload_inputs",
    )
    _run_with_user_secrets_test(
        name = "run_with_user_secrets_test",
        target_under_test = ":sample_action_run",
    )
    _run_with_custom_flags_test(
        name = "run_with_custom_flags_test",
        target_under_test = ":sample_action_run",
    )
    _download_outputs_test(
        name = "download_outputs_test",
        target_under_test = ":sample_action",
    )

    native.test_suite(
        name = name,
        tests = [
            ":upload_inputs_test",
            ":run_with_user_secrets_test",
            ":run_with_custom_flags_test",
            ":download_outputs_test",
        ],
    )
