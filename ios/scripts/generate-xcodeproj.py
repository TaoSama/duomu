#!/usr/bin/env python3
"""Deterministically generate `ios/Duomu.xcodeproj` matching `ios/project.yml`.

Allows macOS Xcode and `xcodebuild` to open and build `Duomu.xcodeproj` directly
without requiring XcodeGen to be installed, while remaining 100% consistent with
`project.yml` if regenerated via `xcodegen generate`.
"""

from __future__ import annotations

import hashlib
from pathlib import Path

IOS_ROOT = Path(__file__).resolve().parent.parent


def uid(seed: str) -> str:
    return hashlib.sha1(f"duomu-ios:{seed}".encode("utf-8")).hexdigest()[:24].upper()


def q(value: str) -> str:
    if value and all(c.isalnum() or c in "._/$" for c in value):
        return value
    escaped = value.replace("\\", "\\\\").replace('"', '\\"')
    return f'"{escaped}"'


def collect_files(base: str, extensions: tuple[str, ...]) -> list[str]:
    root = IOS_ROOT / base
    results: list[str] = []
    for p in sorted(root.rglob("*")):
        if p.is_file() and p.suffix in extensions:
            rel = p.relative_to(IOS_ROOT).as_posix()
            # Skip individual images inside .xcassets (the .xcassets directory itself is added)
            if ".xcassets/" in rel:
                continue
            results.append(rel)
    return results


def build_pbxproj() -> str:
    app_own_sources = collect_files("Duomu", (".swift",))
    # Both entry points must compile these sources in the app and the extension.
    shared_app_sources = [
        "DuomuWidgets/LiveActivity/LiveActivityIntents.swift",
        "DuomuWidgets/Shared/WidgetPawMark.swift",
    ]
    app_sources = app_own_sources + shared_app_sources
    app_resources = [
        "Duomu/Resources/Assets.xcassets",
        "Duomu/Resources/Localizable.xcstrings",
        "Duomu/Resources/InfoPlist.xcstrings",
        "Duomu/Resources/PrivacyInfo.xcprivacy",
    ]
    widget_sources = collect_files("DuomuWidgets", (".swift",))
    widget_resources = [
        "DuomuWidgets/Resources/PrivacyInfo.xcprivacy",
    ]
    support_files = [
        "Config/Base.xcconfig",
        "Config/Debug.xcconfig",
        "Config/Release.xcconfig",
        "Duomu/Info.plist",
        "Duomu/Duomu.entitlements",
        "DuomuWidgets/Info.plist",
        "DuomuWidgets/DuomuWidgets.entitlements",
    ]

    file_types = {
        ".swift": "sourcecode.swift",
        ".xcassets": "folder.assetcatalog",
        ".xcstrings": "text.json.xcstrings",
        ".xcprivacy": "text.xml",
        ".plist": "text.plist.xml",
        ".entitlements": "text.plist.entitlements",
        ".xcconfig": "text.xcconfig",
    }
    all_file_refs: dict[str, tuple[str, str]] = {}
    for p in app_sources + app_resources + widget_sources + widget_resources + support_files:
        if p not in all_file_refs:
            all_file_refs[p] = (uid(f"fileref:{p}"), file_types.get(Path(p).suffix, "text"))

    # Product references
    app_product_id = uid("product:Duomu.app")
    widget_product_id = uid("product:DuomuWidgets.appex")

    # Package references
    local_pkg_id = uid("pkg:DuomuCore")
    pkg_dep_app_id = uid("pkgdep:Duomu:DuomuCore")
    pkg_dep_widget_id = uid("pkgdep:DuomuWidgets:DuomuCore")
    pkg_build_app_id = uid("buildfile:Duomu:DuomuCore")
    pkg_build_widget_id = uid("buildfile:DuomuWidgets:DuomuCore")

    # Embed extension build file
    embed_widget_bf_id = uid("buildfile:embed:DuomuWidgets.appex")

    # Target & project IDs
    project_id = uid("project:Duomu")
    app_target_id = uid("target:Duomu")
    widget_target_id = uid("target:DuomuWidgets")
    target_dep_id = uid("targetdep:Duomu->DuomuWidgets")
    proxy_id = uid("proxy:DuomuWidgets")

    # Build phases
    app_sources_phase = uid("phase:Duomu:sources")
    app_frameworks_phase = uid("phase:Duomu:frameworks")
    app_resources_phase = uid("phase:Duomu:resources")
    app_embed_phase = uid("phase:Duomu:embed")

    widget_sources_phase = uid("phase:DuomuWidgets:sources")
    widget_frameworks_phase = uid("phase:DuomuWidgets:frameworks")
    widget_resources_phase = uid("phase:DuomuWidgets:resources")

    # Config lists & configs
    proj_cfg_list = uid("cfglist:project")
    proj_cfg_debug = uid("cfg:project:Debug")
    proj_cfg_release = uid("cfg:project:Release")

    app_cfg_list = uid("cfglist:Duomu")
    app_cfg_debug = uid("cfg:Duomu:Debug")
    app_cfg_release = uid("cfg:Duomu:Release")

    widget_cfg_list = uid("cfglist:DuomuWidgets")
    widget_cfg_debug = uid("cfg:DuomuWidgets:Debug")
    widget_cfg_release = uid("cfg:DuomuWidgets:Release")

    # Groups
    main_group_id = uid("group:root")
    products_group_id = uid("group:Products")
    config_group_id = uid("group:Config")
    duomu_group_id = uid("group:Duomu")
    widgets_group_id = uid("group:DuomuWidgets")

    # Build files section
    build_files: list[str] = []

    def build_entries(paths: list[str], prefix: str, phase: str) -> list[tuple[str, str]]:
        entries: list[tuple[str, str]] = []
        for p in paths:
            bfid = uid(f"{prefix}:{p}")
            fid = all_file_refs[p][0]
            name = Path(p).name
            build_files.append(f"\t\t{bfid} /* {name} in {phase} */ = {{isa = PBXBuildFile; fileRef = {fid} /* {name} */; }};")
            entries.append((bfid, name))
        return entries

    app_src_bfs = build_entries(app_sources, "bf:app:src", "Sources")
    app_res_bfs = build_entries(app_resources, "bf:app:res", "Resources")
    widget_src_bfs = build_entries(widget_sources, "bf:widget:src", "Sources")
    widget_res_bfs = build_entries(widget_resources, "bf:widget:res", "Resources")

    build_files.append(f"\t\t{pkg_build_app_id} /* DuomuCore in Frameworks */ = {{isa = PBXBuildFile; productRef = {pkg_dep_app_id} /* DuomuCore */; }};")
    build_files.append(f"\t\t{pkg_build_widget_id} /* DuomuCore in Frameworks */ = {{isa = PBXBuildFile; productRef = {pkg_dep_widget_id} /* DuomuCore */; }};")
    build_files.append(
        f"\t\t{embed_widget_bf_id} /* DuomuWidgets.appex in Embed Foundation Extensions */ = "
        f"{{isa = PBXBuildFile; fileRef = {widget_product_id} /* DuomuWidgets.appex */; settings = {{ATTRIBUTES = (RemoveHeadersOnCopy, ); }}; }};"
    )

    # File references section
    file_refs_lines: list[str] = []
    for path, (fid, ftype) in all_file_refs.items():
        name = Path(path).name
        file_refs_lines.append(
            f"\t\t{fid} /* {name} */ = {{isa = PBXFileReference; lastKnownFileType = {ftype}; name = {q(name)}; path = {q(path)}; sourceTree = SOURCE_ROOT; }};"
        )
    file_refs_lines.append(
        f"\t\t{app_product_id} /* Duomu.app */ = {{isa = PBXFileReference; explicitFileType = wrapper.application; includeInIndex = 0; path = Duomu.app; sourceTree = BUILT_PRODUCTS_DIR; }};"
    )
    file_refs_lines.append(
        f"\t\t{widget_product_id} /* DuomuWidgets.appex */ = {{isa = PBXFileReference; explicitFileType = \"wrapper.app-extension\"; includeInIndex = 0; path = DuomuWidgets.appex; sourceTree = BUILT_PRODUCTS_DIR; }};"
    )

    debug_xcconfig_ref = all_file_refs["Config/Debug.xcconfig"][0]
    release_xcconfig_ref = all_file_refs["Config/Release.xcconfig"][0]

    def fmt_list(entries: list[tuple[str, str]]) -> str:
        return "\n".join(f"\t\t\t\t{eid} /* {label} */," for eid, label in entries)

    def fmt_phase(phase_id: str, label: str, isa: str, entries: list[tuple[str, str]]) -> str:
        return (
            f"\t\t{phase_id} /* {label} */ = {{\n"
            f"\t\t\tisa = {isa};\n"
            f"\t\t\tbuildActionMask = 2147483647;\n"
            f"\t\t\tfiles = (\n"
            f"{fmt_list(entries)}\n"
            f"\t\t\t);\n"
            f"\t\t\trunOnlyForDeploymentPostprocessing = 0;\n"
            f"\t\t}};"
        )

    def fmt_config(cfg_id: str, name: str, xcconfig_ref: str, settings: str) -> str:
        return (
            f"\t\t{cfg_id} /* {name} */ = {{\n"
            f"\t\t\tisa = XCBuildConfiguration;\n"
            f"\t\t\tbaseConfigurationReference = {xcconfig_ref} /* {name}.xcconfig */;\n"
            f"\t\t\tbuildSettings = {{\n"
            f"{settings}\n"
            f"\t\t\t}};\n"
            f"\t\t\tname = {name};\n"
            f"\t\t}};"
        )

    app_settings = """\t\t\t\tASSETCATALOG_COMPILER_APPICON_NAME = AppIcon;
\t\t\t\tCODE_SIGN_ENTITLEMENTS = Duomu/Duomu.entitlements;
\t\t\t\tINFOPLIST_FILE = Duomu/Info.plist;
\t\t\t\tLD_RUNPATH_SEARCH_PATHS = (
\t\t\t\t\t"$(inherited)",
\t\t\t\t\t"@executable_path/Frameworks",
\t\t\t\t);
\t\t\t\tPRODUCT_BUNDLE_IDENTIFIER = "$(DUOMU_BUNDLE_ID)";
\t\t\t\tPRODUCT_NAME = Duomu;
\t\t\t\tPROVISIONING_PROFILE_SPECIFIER = "$(DUOMU_APP_PROVISIONING_PROFILE)";"""

    widget_settings = """\t\t\t\tAPPLICATION_EXTENSION_API_ONLY = YES;
\t\t\t\tCODE_SIGN_ENTITLEMENTS = DuomuWidgets/DuomuWidgets.entitlements;
\t\t\t\tINFOPLIST_FILE = DuomuWidgets/Info.plist;
\t\t\t\tLD_RUNPATH_SEARCH_PATHS = (
\t\t\t\t\t"$(inherited)",
\t\t\t\t\t"@executable_path/Frameworks",
\t\t\t\t\t"@executable_path/../../Frameworks",
\t\t\t\t);
\t\t\t\tPRODUCT_BUNDLE_IDENTIFIER = "$(DUOMU_WIDGETS_BUNDLE_ID)";
\t\t\t\tPRODUCT_NAME = DuomuWidgets;
\t\t\t\tPROVISIONING_PROFILE_SPECIFIER = "$(DUOMU_WIDGETS_PROVISIONING_PROFILE)";
\t\t\t\tSKIP_INSTALL = YES;"""

    config_children = [(all_file_refs[p][0], Path(p).name) for p in support_files if p.startswith("Config/")]
    duomu_children = [(all_file_refs[p][0], Path(p).name) for p in app_own_sources + app_resources + ["Duomu/Info.plist", "Duomu/Duomu.entitlements"]]
    widget_children = [(all_file_refs[p][0], Path(p).name) for p in widget_sources + widget_resources + ["DuomuWidgets/Info.plist", "DuomuWidgets/DuomuWidgets.entitlements"]]

    return f"""// !$*UTF8*$!
{{
\tarchiveVersion = 1;
\tclasses = {{
\t}};
\tobjectVersion = 56;
\tobjects = {{

/* Begin PBXBuildFile section */
{chr(10).join(build_files)}
/* End PBXBuildFile section */

/* Begin PBXContainerItemProxy section */
\t\t{proxy_id} /* PBXContainerItemProxy */ = {{
\t\t\tisa = PBXContainerItemProxy;
\t\t\tcontainerPortal = {project_id} /* Project object */;
\t\t\tproxyType = 1;
\t\t\tremoteGlobalIDString = {widget_target_id};
\t\t\tremoteInfo = DuomuWidgets;
\t\t}};
/* End PBXContainerItemProxy section */

/* Begin PBXCopyFilesBuildPhase section */
\t\t{app_embed_phase} /* Embed Foundation Extensions */ = {{
\t\t\tisa = PBXCopyFilesBuildPhase;
\t\t\tbuildActionMask = 2147483647;
\t\t\tdstPath = "";
\t\t\tdstSubfolderSpec = 13;
\t\t\tfiles = (
\t\t\t\t{embed_widget_bf_id} /* DuomuWidgets.appex in Embed Foundation Extensions */,
\t\t\t);
\t\t\tname = "Embed Foundation Extensions";
\t\t\trunOnlyForDeploymentPostprocessing = 0;
\t\t}};
/* End PBXCopyFilesBuildPhase section */

/* Begin PBXFileReference section */
{chr(10).join(file_refs_lines)}
/* End PBXFileReference section */

/* Begin PBXFrameworksBuildPhase section */
{fmt_phase(app_frameworks_phase, "Frameworks", "PBXFrameworksBuildPhase", [(pkg_build_app_id, "DuomuCore in Frameworks")])}
{fmt_phase(widget_frameworks_phase, "Frameworks", "PBXFrameworksBuildPhase", [(pkg_build_widget_id, "DuomuCore in Frameworks")])}
/* End PBXFrameworksBuildPhase section */

/* Begin PBXGroup section */
\t\t{main_group_id} = {{
\t\t\tisa = PBXGroup;
\t\t\tchildren = (
\t\t\t\t{config_group_id} /* Config */,
\t\t\t\t{duomu_group_id} /* Duomu */,
\t\t\t\t{widgets_group_id} /* DuomuWidgets */,
\t\t\t\t{products_group_id} /* Products */,
\t\t\t);
\t\t\tsourceTree = "<group>";
\t\t}};
\t\t{config_group_id} /* Config */ = {{
\t\t\tisa = PBXGroup;
\t\t\tchildren = (
{fmt_list(config_children)}
\t\t\t);
\t\t\tname = Config;
\t\t\tsourceTree = "<group>";
\t\t}};
\t\t{duomu_group_id} /* Duomu */ = {{
\t\t\tisa = PBXGroup;
\t\t\tchildren = (
{fmt_list(duomu_children)}
\t\t\t);
\t\t\tname = Duomu;
\t\t\tsourceTree = "<group>";
\t\t}};
\t\t{widgets_group_id} /* DuomuWidgets */ = {{
\t\t\tisa = PBXGroup;
\t\t\tchildren = (
{fmt_list(widget_children)}
\t\t\t);
\t\t\tname = DuomuWidgets;
\t\t\tsourceTree = "<group>";
\t\t}};
\t\t{products_group_id} /* Products */ = {{
\t\t\tisa = PBXGroup;
\t\t\tchildren = (
\t\t\t\t{app_product_id} /* Duomu.app */,
\t\t\t\t{widget_product_id} /* DuomuWidgets.appex */,
\t\t\t);
\t\t\tname = Products;
\t\t\tsourceTree = "<group>";
\t\t}};
/* End PBXGroup section */

/* Begin PBXNativeTarget section */
\t\t{app_target_id} /* Duomu */ = {{
\t\t\tisa = PBXNativeTarget;
\t\t\tbuildConfigurationList = {app_cfg_list} /* Build configuration list for PBXNativeTarget "Duomu" */;
\t\t\tbuildPhases = (
\t\t\t\t{app_sources_phase} /* Sources */,
\t\t\t\t{app_frameworks_phase} /* Frameworks */,
\t\t\t\t{app_resources_phase} /* Resources */,
\t\t\t\t{app_embed_phase} /* Embed Foundation Extensions */,
\t\t\t);
\t\t\tbuildRules = (
\t\t\t);
\t\t\tdependencies = (
\t\t\t\t{target_dep_id} /* PBXTargetDependency */,
\t\t\t);
\t\t\tname = Duomu;
\t\t\tpackageProductDependencies = (
\t\t\t\t{pkg_dep_app_id} /* DuomuCore */,
\t\t\t);
\t\t\tproductName = Duomu;
\t\t\tproductReference = {app_product_id} /* Duomu.app */;
\t\t\tproductType = "com.apple.product-type.application";
\t\t}};
\t\t{widget_target_id} /* DuomuWidgets */ = {{
\t\t\tisa = PBXNativeTarget;
\t\t\tbuildConfigurationList = {widget_cfg_list} /* Build configuration list for PBXNativeTarget "DuomuWidgets" */;
\t\t\tbuildPhases = (
\t\t\t\t{widget_sources_phase} /* Sources */,
\t\t\t\t{widget_frameworks_phase} /* Frameworks */,
\t\t\t\t{widget_resources_phase} /* Resources */,
\t\t\t);
\t\t\tbuildRules = (
\t\t\t);
\t\t\tdependencies = (
\t\t\t);
\t\t\tname = DuomuWidgets;
\t\t\tpackageProductDependencies = (
\t\t\t\t{pkg_dep_widget_id} /* DuomuCore */,
\t\t\t);
\t\t\tproductName = DuomuWidgets;
\t\t\tproductReference = {widget_product_id} /* DuomuWidgets.appex */;
\t\t\tproductType = "com.apple.product-type.app-extension";
\t\t}};
/* End PBXNativeTarget section */

/* Begin PBXProject section */
\t\t{project_id} /* Project object */ = {{
\t\t\tisa = PBXProject;
\t\t\tattributes = {{
\t\t\t\tBuildIndependentTargetsInParallel = 1;
\t\t\t\tLastSwiftUpdateCheck = 1600;
\t\t\t\tLastUpgradeCheck = 1600;
\t\t\t}};
\t\t\tbuildConfigurationList = {proj_cfg_list} /* Build configuration list for PBXProject "Duomu" */;
\t\t\tcompatibilityVersion = "Xcode 14.0";
\t\t\tdevelopmentRegion = "zh-Hans";
\t\t\thasScannedForEncodings = 0;
\t\t\tknownRegions = (
\t\t\t\t"zh-Hans",
\t\t\t\ten,
\t\t\t\tBase,
\t\t\t);
\t\t\tmainGroup = {main_group_id};
\t\t\tpackageReferences = (
\t\t\t\t{local_pkg_id} /* XCLocalSwiftPackageReference "Packages/DuomuCore" */,
\t\t\t);
\t\t\tproductRefGroup = {products_group_id} /* Products */;
\t\t\tprojectDirPath = "";
\t\t\tprojectRoot = "";
\t\t\ttargets = (
\t\t\t\t{app_target_id} /* Duomu */,
\t\t\t\t{widget_target_id} /* DuomuWidgets */,
\t\t\t);
\t\t}};
/* End PBXProject section */

/* Begin PBXResourcesBuildPhase section */
{fmt_phase(app_resources_phase, "Resources", "PBXResourcesBuildPhase", app_res_bfs)}
{fmt_phase(widget_resources_phase, "Resources", "PBXResourcesBuildPhase", widget_res_bfs)}
/* End PBXResourcesBuildPhase section */

/* Begin PBXSourcesBuildPhase section */
{fmt_phase(app_sources_phase, "Sources", "PBXSourcesBuildPhase", app_src_bfs)}
{fmt_phase(widget_sources_phase, "Sources", "PBXSourcesBuildPhase", widget_src_bfs)}
/* End PBXSourcesBuildPhase section */

/* Begin PBXTargetDependency section */
\t\t{target_dep_id} /* PBXTargetDependency */ = {{
\t\t\tisa = PBXTargetDependency;
\t\t\ttarget = {widget_target_id} /* DuomuWidgets */;
\t\t\ttargetProxy = {proxy_id} /* PBXContainerItemProxy */;
\t\t}};
/* End PBXTargetDependency section */

/* Begin XCBuildConfiguration section */
\t\t{proj_cfg_debug} /* Debug */ = {{
\t\t\tisa = XCBuildConfiguration;
\t\t\tbaseConfigurationReference = {debug_xcconfig_ref} /* Debug.xcconfig */;
\t\t\tbuildSettings = {{
\t\t\t\tCLANG_ENABLE_MODULES = YES;
\t\t\t\tCODE_SIGN_STYLE = Automatic;
\t\t\t\tIPHONEOS_DEPLOYMENT_TARGET = 17.0;
\t\t\t\tSDKROOT = iphoneos;
\t\t\t\tSWIFT_OPTIMIZATION_LEVEL = "-Onone";
\t\t\t\tSWIFT_VERSION = 5.10;
\t\t\t\tTARGETED_DEVICE_FAMILY = 1;
\t\t\t}};
\t\t\tname = Debug;
\t\t}};
\t\t{proj_cfg_release} /* Release */ = {{
\t\t\tisa = XCBuildConfiguration;
\t\t\tbaseConfigurationReference = {release_xcconfig_ref} /* Release.xcconfig */;
\t\t\tbuildSettings = {{
\t\t\t\tCLANG_ENABLE_MODULES = YES;
\t\t\t\tCODE_SIGN_STYLE = Automatic;
\t\t\t\tIPHONEOS_DEPLOYMENT_TARGET = 17.0;
\t\t\t\tSDKROOT = iphoneos;
\t\t\t\tSWIFT_COMPILATION_MODE = wholemodule;
\t\t\t\tSWIFT_VERSION = 5.10;
\t\t\t\tTARGETED_DEVICE_FAMILY = 1;
\t\t\t}};
\t\t\tname = Release;
\t\t}};
{fmt_config(app_cfg_debug, "Debug", debug_xcconfig_ref, app_settings)}
{fmt_config(app_cfg_release, "Release", release_xcconfig_ref, app_settings)}
{fmt_config(widget_cfg_debug, "Debug", debug_xcconfig_ref, widget_settings)}
{fmt_config(widget_cfg_release, "Release", release_xcconfig_ref, widget_settings)}
/* End XCBuildConfiguration section */

/* Begin XCConfigurationList section */
\t\t{proj_cfg_list} /* Build configuration list for PBXProject "Duomu" */ = {{
\t\t\tisa = XCConfigurationList;
\t\t\tbuildConfigurations = (
\t\t\t\t{proj_cfg_debug} /* Debug */,
\t\t\t\t{proj_cfg_release} /* Release */,
\t\t\t);
\t\t\tdefaultConfigurationIsVisible = 0;
\t\t\tdefaultConfigurationName = Release;
\t\t}};
\t\t{app_cfg_list} /* Build configuration list for PBXNativeTarget "Duomu" */ = {{
\t\t\tisa = XCConfigurationList;
\t\t\tbuildConfigurations = (
\t\t\t\t{app_cfg_debug} /* Debug */,
\t\t\t\t{app_cfg_release} /* Release */,
\t\t\t);
\t\t\tdefaultConfigurationIsVisible = 0;
\t\t\tdefaultConfigurationName = Release;
\t\t}};
\t\t{widget_cfg_list} /* Build configuration list for PBXNativeTarget "DuomuWidgets" */ = {{
\t\t\tisa = XCConfigurationList;
\t\t\tbuildConfigurations = (
\t\t\t\t{widget_cfg_debug} /* Debug */,
\t\t\t\t{widget_cfg_release} /* Release */,
\t\t\t);
\t\t\tdefaultConfigurationIsVisible = 0;
\t\t\tdefaultConfigurationName = Release;
\t\t}};
/* End XCConfigurationList section */

/* Begin XCLocalSwiftPackageReference section */
\t\t{local_pkg_id} /* XCLocalSwiftPackageReference "Packages/DuomuCore" */ = {{
\t\t\tisa = XCLocalSwiftPackageReference;
\t\t\trelativePath = Packages/DuomuCore;
\t\t}};
/* End XCLocalSwiftPackageReference section */

/* Begin XCSwiftPackageProductDependency section */
\t\t{pkg_dep_app_id} /* DuomuCore */ = {{
\t\t\tisa = XCSwiftPackageProductDependency;
\t\t\tpackage = {local_pkg_id} /* XCLocalSwiftPackageReference "Packages/DuomuCore" */;
\t\t\tproductName = DuomuCore;
\t\t}};
\t\t{pkg_dep_widget_id} /* DuomuCore */ = {{
\t\t\tisa = XCSwiftPackageProductDependency;
\t\t\tpackage = {local_pkg_id} /* XCLocalSwiftPackageReference "Packages/DuomuCore" */;
\t\t\tproductName = DuomuCore;
\t\t}};
/* End XCSwiftPackageProductDependency section */
\t}};
\trootObject = {project_id} /* Project object */;
}}
"""


def build_scheme(target_name: str, product_name: str, target_id: str, include_widget: bool) -> str:
    def build_entry(blueprint_id: str, buildable_name: str, blueprint_name: str) -> str:
        return f"""         <BuildActionEntry
            buildForTesting = "YES"
            buildForRunning = "YES"
            buildForProfiling = "YES"
            buildForArchiving = "YES"
            buildForAnalyzing = "YES">
            <BuildableReference
               BuildableIdentifier = "primary"
               BlueprintIdentifier = "{blueprint_id}"
               BuildableName = "{buildable_name}"
               BlueprintName = "{blueprint_name}"
               ReferencedContainer = "container:Duomu.xcodeproj">
            </BuildableReference>
         </BuildActionEntry>
"""

    entries = build_entry(target_id, product_name, target_name)
    if include_widget:
        entries += build_entry(uid("target:DuomuWidgets"), "DuomuWidgets.appex", "DuomuWidgets")

    runnable = f"""      <BuildableProductRunnable
         runnableDebuggingMode = "0">
         <BuildableReference
            BuildableIdentifier = "primary"
            BlueprintIdentifier = "{target_id}"
            BuildableName = "{product_name}"
            BlueprintName = "{target_name}"
            ReferencedContainer = "container:Duomu.xcodeproj">
         </BuildableReference>
      </BuildableProductRunnable>"""

    return f"""<?xml version="1.0" encoding="UTF-8"?>
<Scheme
   LastUpgradeVersion = "1600"
   version = "1.7">
   <BuildAction
      parallelizeBuildables = "YES"
      buildImplicitDependencies = "YES">
      <BuildActionEntries>
{entries}      </BuildActionEntries>
   </BuildAction>
   <TestAction
      buildConfiguration = "Debug"
      selectedDebuggerIdentifier = "Xcode.DebuggerFoundation.Debugger.LLDB"
      selectedLauncherIdentifier = "Xcode.DebuggerFoundation.Launcher.LLDB"
      shouldUseLaunchSchemeArgsEnv = "YES">
      <Testables>
      </Testables>
   </TestAction>
   <LaunchAction
      buildConfiguration = "Debug"
      selectedDebuggerIdentifier = "Xcode.DebuggerFoundation.Debugger.LLDB"
      selectedLauncherIdentifier = "Xcode.DebuggerFoundation.Launcher.LLDB"
      launchStyle = "0"
      useCustomWorkingDirectory = "NO"
      ignoresPersistentStateOnLaunch = "NO"
      debugDocumentVersioning = "YES"
      debugServiceExtension = "internal"
      allowLocationSimulation = "YES">
{runnable}
   </LaunchAction>
   <ProfileAction
      buildConfiguration = "Release"
      shouldUseLaunchSchemeArgsEnv = "YES"
      savedToolIdentifier = ""
      useCustomWorkingDirectory = "NO"
      debugDocumentVersioning = "YES">
{runnable}
   </ProfileAction>
   <AnalyzeAction
      buildConfiguration = "Debug">
   </AnalyzeAction>
   <ArchiveAction
      buildConfiguration = "Release"
      revealArchiveInOrganizer = "YES">
   </ArchiveAction>
</Scheme>
"""


def main() -> None:
    xcodeproj = IOS_ROOT / "Duomu.xcodeproj"
    schemes_dir = xcodeproj / "xcshareddata/xcschemes"
    schemes_dir.mkdir(parents=True, exist_ok=True)

    pbx = build_pbxproj()
    (xcodeproj / "project.pbxproj").write_text(pbx, encoding="utf-8")

    (schemes_dir / "Duomu.xcscheme").write_text(
        build_scheme("Duomu", "Duomu.app", uid("target:Duomu"), include_widget=True),
        encoding="utf-8",
    )
    (schemes_dir / "DuomuWidgets.xcscheme").write_text(
        build_scheme("DuomuWidgets", "DuomuWidgets.appex", uid("target:DuomuWidgets"), include_widget=False),
        encoding="utf-8",
    )
    print(f"generated {xcodeproj} (pbxproj {len(pbx)} bytes, 2 shared schemes)")


if __name__ == "__main__":
    main()
