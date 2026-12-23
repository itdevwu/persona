// Lazy-loaded UI Layout Export & Import Dialog (#28869).
// Loaded on demand from the Layout Tools (…) menu so first-screen and initial workbench chunks pay 0 B.
import { useCallback, useId, useMemo, useRef, useState, type ChangeEvent, type DragEvent } from "react";
import { t } from "../../../i18n";
import { getOverviewPrefs } from "../../../lib/overview-cards";
import { getSidebarPrefs } from "../../../lib/sidebar-pages";
import { uIPlacementScope, type UIPlacementScope } from "../../../lib/ui-placements-wire";
import { toast } from "../../../ui/atoms";
import { DisclosureButton } from "../../../ui/Disclosure";
import { Icon } from "../../../ui/icons";
import { useModalBackground } from "../../../ui/modal-background";
import { useEscapeClose, useModalFocus } from "../../../ui/overlay";
import { getWorkbenchItem, getWorkbenchRegion } from "../interface-layout-catalog";
import {
  buildLayoutExportDocument,
  defaultImportMapping,
  executeLayoutImport,
  LAYOUT_TRANSFER_MAX_BYTES,
  layoutExportFilename,
  listCustomizedPublicScopes,
  parseLayoutTransferJson,
  planLayoutImport,
  serializeLayoutExportDocument,
  summarizeLayoutExportDocument,
  type LayoutExportRange,
  type LayoutImportExecutionResult,
  type LayoutImportSkippedItem,
  type LayoutImportSkipReason,
  type LayoutImportTargetMapping,
  type LayoutTransferDocument,
  type LayoutTransferParseError,
} from "../interface-layout-transfer";
import type { WorkbenchController } from "./useWorkbenchController";
import { scopeLabelFor } from "./useWorkbenchNavigation";

export type LayoutTransferMode = "export" | "import";

export interface LayoutTransferDialogProps {
  mode: LayoutTransferMode;
  controller: WorkbenchController;
  onClose: () => void;
}

function formatParseError(error: LayoutTransferParseError): string {
  switch (error.code) {
    case "empty_input":
      return t("settings-ui-layout.transfer_err_empty_input");
    case "file_too_large": {
      const actual = Math.max(1, Math.ceil((error.actualBytes ?? LAYOUT_TRANSFER_MAX_BYTES + 1) / 1024));
      const max = Math.round((error.maxBytes ?? LAYOUT_TRANSFER_MAX_BYTES) / 1024);
      return t("settings-ui-layout.transfer_err_file_too_large", { actual, max });
    }
    case "invalid_json":
      return t("settings-ui-layout.transfer_err_invalid_json");
    case "invalid_structure":
      return t("settings-ui-layout.transfer_err_invalid_structure");
    case "unsupported_schema":
      return t("settings-ui-layout.transfer_err_unsupported_schema");
    case "unsupported_version":
      return t("settings-ui-layout.transfer_err_unsupported_version");
    case "invalid_source_scope":
      return t("settings-ui-layout.transfer_err_invalid_source_scope");
    case "empty_scopes":
      return t("settings-ui-layout.transfer_err_empty_scopes");
    case "invalid_scope":
      return t("settings-ui-layout.transfer_err_invalid_scope");
    case "invalid_regions":
      return t("settings-ui-layout.transfer_err_invalid_regions");
    case "invalid_timeline":
      return t("settings-ui-layout.transfer_err_invalid_timeline");
    case "invalid_sidebar_prefs":
      return t("settings-ui-layout.transfer_err_invalid_sidebar_prefs");
    case "invalid_overview_prefs":
      return t("settings-ui-layout.transfer_err_invalid_overview_prefs");
  }
}

function skipReasonLabel(reason: LayoutImportSkipReason): string {
  switch (reason) {
    case "private_region":
      return t("settings-ui-layout.transfer_import_skip_private_region");
    case "unavailable_region":
      return t("settings-ui-layout.transfer_import_skip_unavailable_region");
    case "unavailable_entry":
      return t("settings-ui-layout.transfer_import_skip_unavailable_entry");
    case "unsupported_option":
      return t("settings-ui-layout.transfer_import_skip_unsupported_option");
    case "timeline_unavailable":
      return t("settings-ui-layout.transfer_import_skip_timeline_unavailable");
    case "unsupported_timeline_option":
      return t("settings-ui-layout.transfer_import_skip_unsupported_timeline_option");
  }
}

function skippedItemTitle(item: LayoutImportSkippedItem): { primary: string; secondary?: string } {
  if (item.entryId) {
    const found = getWorkbenchItem(item.entryId);
    const region = item.regionId ? getWorkbenchRegion(item.regionId) : undefined;
    return {
      primary: found ? t(found.item.titleKey) : item.entryId,
      secondary: region ? t(region.titleKey) : item.regionId,
    };
  }
  if (item.regionId) {
    const region = getWorkbenchRegion(item.regionId);
    return { primary: region ? t(region.titleKey) : item.regionId };
  }
  return { primary: item.detail ?? scopeLabelFor(item.scope) };
}

function statusBadgeLabel(status: "succeeded" | "partial" | "conflict" | "failed"): string {
  switch (status) {
    case "succeeded":
      return t("settings-ui-layout.transfer_import_status_succeeded");
    case "partial":
      return t("settings-ui-layout.transfer_import_status_partial");
    case "conflict":
      return t("settings-ui-layout.transfer_import_status_conflict");
    case "failed":
      return t("settings-ui-layout.transfer_import_status_failed");
  }
}

function statusBadgeTone(status: "succeeded" | "partial" | "conflict" | "failed"): "succeeded" | "conflict" | "failed" {
  if (status === "succeeded") return "succeeded";
  if (status === "partial" || status === "conflict") return "conflict";
  return "failed";
}

function downloadJsonFile(filename: string, jsonText: string) {
  const blob = new Blob([jsonText], { type: "application/json;charset=utf-8" });
  const url = URL.createObjectURL(blob);
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = filename;
  document.body.appendChild(anchor);
  anchor.click();
  anchor.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export function LayoutTransferDialog({ mode, controller, onClose }: LayoutTransferDialogProps) {
  const { navigation, layout, status } = controller;
  const { effectiveScope, formFactor } = navigation;
  const {
    snapshot,
    privateSnapshot,
    shownManagerId,
    sidebarPrefs,
    overviewPrefs,
    sidebarNavModified,
    overviewModified,
    isEntryAvailable,
  } = layout;
  const { canWritePlacements, busy } = status;

  const dialogRef = useRef<HTMLDivElement>(null);
  const backdropRef = useRef<HTMLDivElement>(null);
  const fileInputRef = useRef<HTMLInputElement>(null);
  const skippedDetailsId = useId();
  const pasteInputId = useId();

  // Export state
  const [exportRange, setExportRange] = useState<LayoutExportRange>("current");
  const [exportIncludeSidebar, setExportIncludeSidebar] = useState(true);
  const [exportIncludeOverview, setExportIncludeOverview] = useState(true);
  const [copiedJustNow, setCopiedJustNow] = useState(false);

  // Import state
  const [rawText, setRawText] = useState("");
  const [sourceName, setSourceName] = useState<string | null>(null);
  const [draggingFile, setDraggingFile] = useState(false);
  const [parseError, setParseError] = useState<LayoutTransferParseError | null>(null);
  const [parsedDoc, setParsedDoc] = useState<LayoutTransferDocument | null>(null);
  const [parsedScopes, setParsedScopes] = useState<UIPlacementScope[]>([]);
  const [mapping, setMapping] = useState<LayoutImportTargetMapping>({ mode: "original" });
  const [importIncludeSidebar, setImportIncludeSidebar] = useState(true);
  const [importIncludeOverview, setImportIncludeOverview] = useState(true);
  const [showSkippedDetails, setShowSkippedDetails] = useState(false);
  const [importing, setImporting] = useState(false);
  const [executionReport, setExecutionReport] = useState<LayoutImportExecutionResult | null>(null);

  const handleClose = useCallback(() => {
    if (importing) return;
    onClose();
  }, [importing, onClose]);

  useEscapeClose(true, handleClose);
  useModalFocus(dialogRef);
  useModalBackground(backdropRef, dialogRef);

  // Export computations
  const customizedPublicScopes = useMemo(() => listCustomizedPublicScopes(snapshot), [snapshot]);

  const exportDoc = useMemo(
    () =>
      buildLayoutExportDocument({
        publicSnapshot: snapshot,
        sourceScope: effectiveScope,
        range: exportRange,
        includeSidebarPrefs: exportIncludeSidebar,
        includeOverviewPrefs: exportIncludeOverview,
        sidebarPrefs,
        overviewPrefs,
      }),
    [effectiveScope, exportIncludeOverview, exportIncludeSidebar, exportRange, overviewPrefs, sidebarPrefs, snapshot],
  );

  const exportSummary = useMemo(() => summarizeLayoutExportDocument(exportDoc), [exportDoc]);

  const handleDownloadExport = useCallback(() => {
    const freshDoc = buildLayoutExportDocument({
      publicSnapshot: snapshot,
      sourceScope: effectiveScope,
      range: exportRange,
      includeSidebarPrefs: exportIncludeSidebar,
      includeOverviewPrefs: exportIncludeOverview,
      sidebarPrefs: getSidebarPrefs(),
      overviewPrefs: getOverviewPrefs(),
    });
    const filename = layoutExportFilename(effectiveScope, exportRange);
    downloadJsonFile(filename, serializeLayoutExportDocument(freshDoc));
    toast(t("settings-ui-layout.transfer_export_downloaded_toast", { filename }), "ok");
  }, [effectiveScope, exportIncludeOverview, exportIncludeSidebar, exportRange, snapshot]);

  const handleCopyExport = useCallback(async () => {
    const freshDoc = buildLayoutExportDocument({
      publicSnapshot: snapshot,
      sourceScope: effectiveScope,
      range: exportRange,
      includeSidebarPrefs: exportIncludeSidebar,
      includeOverviewPrefs: exportIncludeOverview,
      sidebarPrefs: getSidebarPrefs(),
      overviewPrefs: getOverviewPrefs(),
    });
    const jsonText = serializeLayoutExportDocument(freshDoc);
    try {
      await navigator.clipboard.writeText(jsonText);
      setCopiedJustNow(true);
      toast(t("settings-ui-layout.transfer_export_copied_toast"), "ok");
      setTimeout(() => setCopiedJustNow(false), 1800);
    } catch {
      toast(t("settings-ui-layout.transfer_export_copy_failed"), "error");
    }
  }, [effectiveScope, exportIncludeOverview, exportIncludeSidebar, exportRange, snapshot]);

  // Import parsing
  const applyRawImportInput = useCallback(
    (text: string, filename: string | null) => {
      setRawText(text);
      setSourceName(filename);
      setExecutionReport(null);
      setShowSkippedDetails(false);

      if (!text.trim()) {
        setParsedDoc(null);
        setParsedScopes([]);
        setParseError(null);
        return;
      }

      const result = parseLayoutTransferJson(text);
      if (!result.ok) {
        setParsedDoc(null);
        setParsedScopes([]);
        setParseError(result);
        return;
      }

      setParseError(null);
      setParsedDoc(result.document);
      setParsedScopes(result.scopes);
      setMapping(defaultImportMapping(result.document, effectiveScope));
      setImportIncludeSidebar(result.document.sidebar_prefs !== undefined);
      setImportIncludeOverview(result.document.overview_prefs !== undefined);
    },
    [effectiveScope],
  );

  const readFileBlob = useCallback(
    async (file: File) => {
      if (file.size > LAYOUT_TRANSFER_MAX_BYTES) {
        setParsedDoc(null);
        setParsedScopes([]);
        setSourceName(file.name);
        setExecutionReport(null);
        setParseError({
          ok: false,
          code: "file_too_large",
          actualBytes: file.size,
          maxBytes: LAYOUT_TRANSFER_MAX_BYTES,
        });
        return;
      }
      const text = await file.text();
      applyRawImportInput(text, file.name);
    },
    [applyRawImportInput],
  );

  const handleFileInputChange = useCallback(
    (event: ChangeEvent<HTMLInputElement>) => {
      const file = event.target.files?.[0];
      event.target.value = "";
      if (!file) return;
      void readFileBlob(file);
    },
    [readFileBlob],
  );

  const handleDropZoneDragOver = useCallback((event: DragEvent<HTMLDivElement>) => {
    event.preventDefault();
    setDraggingFile(true);
  }, []);

  const handleDropZoneDragLeave = useCallback((event: DragEvent<HTMLDivElement>) => {
    event.preventDefault();
    setDraggingFile(false);
  }, []);

  const handleDropZoneDrop = useCallback(
    (event: DragEvent<HTMLDivElement>) => {
      event.preventDefault();
      setDraggingFile(false);
      const file = event.dataTransfer.files?.[0];
      if (!file) return;
      void readFileBlob(file);
    },
    [readFileBlob],
  );

  const handleResetImportSource = useCallback(() => {
    setRawText("");
    setSourceName(null);
    setParsedDoc(null);
    setParsedScopes([]);
    setParseError(null);
    setExecutionReport(null);
    setShowSkippedDetails(false);
  }, []);

  const importPlan = useMemo(() => {
    if (!parsedDoc) return null;
    return planLayoutImport({
      document: parsedDoc,
      publicSnapshot: snapshot,
      currentScope: effectiveScope,
      mapping,
      includeSidebarPrefs: importIncludeSidebar,
      includeOverviewPrefs: importIncludeOverview,
      currentSidebarPrefs: sidebarPrefs,
      currentOverviewPrefs: overviewPrefs,
      isEntryAvailable,
    });
  }, [
    effectiveScope,
    importIncludeOverview,
    importIncludeSidebar,
    isEntryAvailable,
    mapping,
    overviewPrefs,
    parsedDoc,
    sidebarPrefs,
    snapshot,
  ]);

  const readOnlyBlocksPublic = Boolean(importPlan && importPlan.totalOperations > 0 && !canWritePlacements);
  const canConfirmImport = Boolean(importPlan && importPlan.hasAnyChanges && !readOnlyBlocksPublic && !importing && !busy);

  const handleConfirmImport = useCallback(async () => {
    if (!importPlan || !canConfirmImport) return;
    setImporting(true);
    setExecutionReport(null);
    try {
      const result = await executeLayoutImport({
        plan: importPlan,
        publicSnapshot: snapshot,
        privateSnapshot,
        shownManagerId,
        currentScope: effectiveScope,
        formFactor,
        currentSidebarPrefs: getSidebarPrefs(),
        currentOverviewPrefs: getOverviewPrefs(),
      });
      if (result.allSucceeded) {
        toast(t("settings-ui-layout.transfer_import_done"), "ok");
        onClose();
      } else {
        setExecutionReport(result);
      }
    } finally {
      setImporting(false);
    }
  }, [canConfirmImport, effectiveScope, formFactor, importPlan, onClose, privateSnapshot, shownManagerId, snapshot]);

  if (typeof document === "undefined") return null;

  const editingScopeLabel = scopeLabelFor(effectiveScope);
  const exportPrefsSummary =
    exportSummary.hasSidebarPrefs && exportSummary.hasOverviewPrefs
      ? t("settings-ui-layout.transfer_summary_prefs_both")
      : exportSummary.hasSidebarPrefs
        ? t("settings-ui-layout.transfer_summary_prefs_sidebar")
        : exportSummary.hasOverviewPrefs
          ? t("settings-ui-layout.transfer_summary_prefs_overview")
          : t("settings-ui-layout.transfer_summary_prefs_none");

  const importChangeCount =
    (importPlan?.totalOperations ?? 0) +
    (importPlan?.sidebarWillChange ? 1 : 0) +
    (importPlan?.overviewWillChange ? 1 : 0);

  return (
    <div
      ref={backdropRef}
      className="uil-copy-dialog-backdrop"
      data-testid="uil-transfer-backdrop"
      onClick={(e) => {
        if (e.target === e.currentTarget) handleClose();
      }}
    >
      <div
        ref={dialogRef}
        className="uil-copy-dialog uil-transfer-dialog outline-none"
        role="dialog"
        aria-modal="true"
        tabIndex={-1}
        data-testid={mode === "export" ? "uil-export-dialog" : "uil-import-dialog"}
        data-transfer-mode={mode}
        aria-label={t(
          mode === "export" ? "settings-ui-layout.transfer_export_title" : "settings-ui-layout.transfer_import_title",
        )}
      >
        <div className="uil-pop-header">
          <div className="uil-pop-title-group">
            <Icon name={mode === "export" ? "download" : "upload"} size={14} stroke={1.9} />
            <h3 className="uil-pop-title">
              {t(
                mode === "export"
                  ? "settings-ui-layout.transfer_export_title"
                  : "settings-ui-layout.transfer_import_title",
              )}
            </h3>
            {mode === "export" && <span className="uil-pop-scope-pill">{editingScopeLabel}</span>}
          </div>
          <button
            type="button"
            className="uil-float-close"
            data-testid="uil-transfer-close"
            disabled={importing}
            aria-label={t("settings-ui-layout.popover_close")}
            onClick={handleClose}
          >
            <Icon name="x" size={12} stroke={2.1} />
          </button>
        </div>

        {mode === "export" ? (
          <>
            <div className="uil-copy-dialog-body">
              <div className="uil-transfer-section" role="radiogroup" aria-label={t("settings-ui-layout.transfer_export_range_label")}>
                <div className="uil-transfer-section-label">{t("settings-ui-layout.transfer_export_range_label")}</div>
                <label className="uil-transfer-radio-card" data-selected={exportRange === "current" ? "true" : undefined}>
                  <input
                    type="radio"
                    name="uil-export-range"
                    value="current"
                    data-testid="uil-export-range-current"
                    checked={exportRange === "current"}
                    onChange={() => setExportRange("current")}
                  />
                  <span className="uil-transfer-radio-copy">
                    <span className="uil-transfer-radio-title">
                      {t("settings-ui-layout.transfer_export_range_current", { scope: editingScopeLabel })}
                    </span>
                    <span className="uil-transfer-radio-sub">
                      {t("settings-ui-layout.transfer_export_range_current_sub")}
                    </span>
                  </span>
                </label>

                <label className="uil-transfer-radio-card" data-selected={exportRange === "all_customized" ? "true" : undefined}>
                  <input
                    type="radio"
                    name="uil-export-range"
                    value="all_customized"
                    data-testid="uil-export-range-all"
                    checked={exportRange === "all_customized"}
                    onChange={() => setExportRange("all_customized")}
                  />
                  <span className="uil-transfer-radio-copy">
                    <span className="uil-transfer-radio-title">
                      {t("settings-ui-layout.transfer_export_range_all")}
                    </span>
                    <span className="uil-transfer-radio-sub">
                      {customizedPublicScopes.length > 0
                        ? t("settings-ui-layout.transfer_export_range_all_sub", {
                            count: customizedPublicScopes.length,
                          })
                        : t("settings-ui-layout.transfer_export_range_all_empty")}
                    </span>
                  </span>
                </label>
              </div>

              <div className="uil-transfer-section">
                <div className="uil-transfer-section-label">{t("settings-ui-layout.transfer_export_options_label")}</div>
                <div className="uil-transfer-check-group">
                  <label className="uil-transfer-check-row">
                    <input
                      type="checkbox"
                      data-testid="uil-export-opt-sidebar"
                      checked={exportIncludeSidebar}
                      onChange={(e) => setExportIncludeSidebar(e.target.checked)}
                    />
                    <span className="uil-transfer-check-label">{t("settings-ui-layout.transfer_opt_sidebar")}</span>
                    <span className="uil-transfer-status-pill" data-active={sidebarNavModified ? "true" : undefined}>
                      {t(
                        sidebarNavModified
                          ? "settings-ui-layout.transfer_opt_status_custom"
                          : "settings-ui-layout.transfer_opt_status_default",
                      )}
                    </span>
                  </label>
                  <label className="uil-transfer-check-row">
                    <input
                      type="checkbox"
                      data-testid="uil-export-opt-overview"
                      checked={exportIncludeOverview}
                      onChange={(e) => setExportIncludeOverview(e.target.checked)}
                    />
                    <span className="uil-transfer-check-label">{t("settings-ui-layout.transfer_opt_overview")}</span>
                    <span className="uil-transfer-status-pill" data-active={overviewModified ? "true" : undefined}>
                      {t(
                        overviewModified
                          ? "settings-ui-layout.transfer_opt_status_custom"
                          : "settings-ui-layout.transfer_opt_status_default",
                      )}
                    </span>
                  </label>
                </div>
              </div>

              <div className="uil-copy-stat-list" data-testid="uil-export-summary">
                <div className="uil-copy-stat-row">
                  <span className="uil-copy-stat-label">{t("settings-ui-layout.transfer_summary_scopes")}</span>
                  <span className="uil-copy-stat-val" data-tone="accent">
                    {t("settings-ui-layout.transfer_count_scopes", { count: exportSummary.scopeCount })}
                  </span>
                </div>
                <div className="uil-copy-stat-row">
                  <span className="uil-copy-stat-label">{t("settings-ui-layout.transfer_summary_regions")}</span>
                  <span className="uil-copy-stat-val" data-tone={exportSummary.regionCount > 0 ? "accent" : "muted"}>
                    {t("settings-ui-layout.transfer_count_regions", { count: exportSummary.regionCount })}
                  </span>
                </div>
                <div className="uil-copy-stat-row">
                  <span className="uil-copy-stat-label">{t("settings-ui-layout.transfer_summary_timeline")}</span>
                  <span className="uil-copy-stat-val" data-tone={exportSummary.timelineCount > 0 ? "accent" : "muted"}>
                    {t("settings-ui-layout.transfer_count_items", { count: exportSummary.timelineCount })}
                  </span>
                </div>
                <div className="uil-copy-stat-row">
                  <span className="uil-copy-stat-label">{t("settings-ui-layout.transfer_summary_prefs")}</span>
                  <span className="uil-copy-stat-val" data-tone={exportSummary.hasSidebarPrefs || exportSummary.hasOverviewPrefs ? undefined : "muted"}>
                    {exportPrefsSummary}
                  </span>
                </div>
              </div>

              <div className="uil-transfer-privacy-note" data-testid="uil-export-privacy-note">
                <Icon name="shield-check" size={14} stroke={1.85} className="shrink-0" />
                <span>{t("settings-ui-layout.transfer_export_privacy_note")}</span>
              </div>
            </div>

            <div className="uil-copy-dialog-footer uil-transfer-footer">
              <button type="button" className="uil-subtle-btn" data-testid="uil-transfer-cancel" onClick={handleClose}>
                {t("settings-ui-layout.nav_group_cancel")}
              </button>
              <div className="uil-copy-dialog-actions">
                <button
                  type="button"
                  className="uil-subtle-btn uil-transfer-secondary-btn"
                  data-testid="uil-export-copy-btn"
                  onClick={() => void handleCopyExport()}
                >
                  <Icon name={copiedJustNow ? "check" : "copy"} size={12} stroke={2} />
                  <span>
                    {t(
                      copiedJustNow
                        ? "settings-ui-layout.transfer_export_copied_btn"
                        : "settings-ui-layout.transfer_export_copy_btn",
                    )}
                  </span>
                </button>
                <button
                  type="button"
                  className="uil-copy-confirm-btn uil-transfer-primary-btn"
                  data-testid="uil-export-download-btn"
                  onClick={handleDownloadExport}
                >
                  <Icon name="download" size={12} stroke={2} />
                  <span>{t("settings-ui-layout.transfer_export_download_btn")}</span>
                </button>
              </div>
            </div>
          </>
        ) : (
          <>
            <div className="uil-copy-dialog-body">
              {!parsedDoc ? (
                <>
                  <div
                    className="uil-transfer-dropzone"
                    data-testid="uil-import-dropzone"
                    data-dragging={draggingFile ? "true" : undefined}
                    onDragOver={handleDropZoneDragOver}
                    onDragLeave={handleDropZoneDragLeave}
                    onDrop={handleDropZoneDrop}
                  >
                    <input
                      ref={fileInputRef}
                      type="file"
                      accept=".json,application/json"
                      className="uil-transfer-file-input"
                      data-testid="uil-import-file-input"
                      onChange={handleFileInputChange}
                    />
                    <Icon name="upload" size={18} stroke={1.8} className="uil-transfer-drop-icon" />
                    <div className="uil-transfer-drop-copy">
                      <span className="uil-transfer-drop-title">{t("settings-ui-layout.transfer_import_drop_title")}</span>
                      <span className="uil-transfer-drop-sub">{t("settings-ui-layout.transfer_import_drop_sub")}</span>
                    </div>
                    <button
                      type="button"
                      className="uil-subtle-btn uil-transfer-choose-btn"
                      data-testid="uil-import-choose-file"
                      onClick={() => fileInputRef.current?.click()}
                    >
                      {t("settings-ui-layout.transfer_import_choose_file")}
                    </button>
                  </div>

                  <div className="uil-transfer-section">
                    <label htmlFor={pasteInputId} className="uil-transfer-section-label">
                      {t("settings-ui-layout.transfer_import_paste_label")}
                    </label>
                    <textarea
                      id={pasteInputId}
                      className="uil-transfer-textarea"
                      data-testid="uil-import-textarea"
                      rows={5}
                      spellCheck={false}
                      value={rawText}
                      placeholder={t("settings-ui-layout.transfer_import_paste_placeholder")}
                      onChange={(e) => applyRawImportInput(e.target.value, null)}
                    />
                  </div>

                  {parseError && (
                    <div className="uil-copy-notice uil-transfer-error" role="alert" data-testid="uil-import-error">
                      <Icon name="warning" size={13} className="shrink-0" />
                      <span>{formatParseError(parseError)}</span>
                    </div>
                  )}
                </>
              ) : (
                <>
                  <div className="uil-transfer-source-bar" data-testid="uil-import-source-bar">
                    <span className="uil-transfer-source-meta">
                      <Icon name="file-text" size={13} stroke={1.85} className="shrink-0 text-ink-2" />
                      <span className="uil-transfer-source-name">
                        {sourceName ?? t("settings-ui-layout.transfer_import_source_pasted")}
                      </span>
                      <span className="uil-pop-scope-pill">
                        {t("settings-ui-layout.transfer_count_scopes", { count: parsedScopes.length })}
                      </span>
                    </span>
                    <button
                      type="button"
                      className="uil-subtle-btn"
                      data-testid="uil-import-replace-btn"
                      disabled={importing}
                      onClick={handleResetImportSource}
                    >
                      {t("settings-ui-layout.transfer_import_replace_btn")}
                    </button>
                  </div>

                  <div className="uil-transfer-section" role="radiogroup" aria-label={t("settings-ui-layout.transfer_import_mapping_label")}>
                    <div className="uil-transfer-section-label">{t("settings-ui-layout.transfer_import_mapping_label")}</div>

                    {parsedScopes.length === 1 ? (
                      <>
                        <label className="uil-transfer-radio-card" data-selected={mapping.mode === "to_current" ? "true" : undefined}>
                          <input
                            type="radio"
                            name="uil-import-mapping"
                            data-testid="uil-import-map-current"
                            checked={mapping.mode === "to_current"}
                            onChange={() => setMapping({ mode: "to_current", sourceScope: parsedScopes[0]! })}
                          />
                          <span className="uil-transfer-radio-copy">
                            <span className="uil-transfer-radio-title">
                              {t("settings-ui-layout.transfer_import_map_to_current", { scope: editingScopeLabel })}
                            </span>
                          </span>
                        </label>
                        {parsedScopes[0] !== effectiveScope && (
                          <label className="uil-transfer-radio-card" data-selected={mapping.mode === "original" ? "true" : undefined}>
                            <input
                              type="radio"
                              name="uil-import-mapping"
                              data-testid="uil-import-map-original"
                              checked={mapping.mode === "original"}
                              onChange={() => setMapping({ mode: "original" })}
                            />
                            <span className="uil-transfer-radio-copy">
                              <span className="uil-transfer-radio-title">
                                {t("settings-ui-layout.transfer_import_map_original_single", {
                                  scope: scopeLabelFor(parsedScopes[0]!),
                                })}
                              </span>
                            </span>
                          </label>
                        )}
                      </>
                    ) : (
                      <>
                        <label className="uil-transfer-radio-card" data-selected={mapping.mode === "original" ? "true" : undefined}>
                          <input
                            type="radio"
                            name="uil-import-mapping"
                            data-testid="uil-import-map-original"
                            checked={mapping.mode === "original"}
                            onChange={() => setMapping({ mode: "original" })}
                          />
                          <span className="uil-transfer-radio-copy">
                            <span className="uil-transfer-radio-title">
                              {t("settings-ui-layout.transfer_import_map_original_multi", {
                                count: parsedScopes.length,
                              })}
                            </span>
                          </span>
                        </label>
                        <label className="uil-transfer-radio-card" data-selected={mapping.mode === "to_current" ? "true" : undefined}>
                          <input
                            type="radio"
                            name="uil-import-mapping"
                            data-testid="uil-import-map-current"
                            checked={mapping.mode === "to_current"}
                            onChange={() =>
                              setMapping({
                                mode: "to_current",
                                sourceScope: parsedScopes.includes(effectiveScope) ? effectiveScope : parsedScopes[0]!,
                              })
                            }
                          />
                          <span className="uil-transfer-radio-copy">
                            <span className="uil-transfer-radio-title">
                              {t("settings-ui-layout.transfer_import_map_pick_single", { scope: editingScopeLabel })}
                            </span>
                            {mapping.mode === "to_current" && (
                              <select
                                className="uil-transfer-scope-select"
                                data-testid="uil-import-source-scope-select"
                                aria-label={t("settings-ui-layout.transfer_import_pick_scope_aria")}
                                value={mapping.sourceScope}
                                onChange={(e) =>
                                  setMapping({
                                    mode: "to_current",
                                    sourceScope: uIPlacementScope(e.target.value),
                                  })
                                }
                              >
                                {parsedScopes.map((scope) => (
                                  <option key={scope} value={scope}>
                                    {scopeLabelFor(scope)}
                                  </option>
                                ))}
                              </select>
                            )}
                          </span>
                        </label>
                      </>
                    )}
                  </div>

                  {(parsedDoc.sidebar_prefs !== undefined || parsedDoc.overview_prefs !== undefined) && importPlan && (
                    <div className="uil-transfer-section">
                      <div className="uil-transfer-section-label">{t("settings-ui-layout.transfer_export_options_label")}</div>
                      <div className="uil-transfer-check-group">
                        {parsedDoc.sidebar_prefs !== undefined && (
                          <label className="uil-transfer-check-row">
                            <input
                              type="checkbox"
                              data-testid="uil-import-opt-sidebar"
                              checked={importIncludeSidebar}
                              onChange={(e) => setImportIncludeSidebar(e.target.checked)}
                            />
                            <span className="uil-transfer-check-label">{t("settings-ui-layout.transfer_import_opt_sidebar")}</span>
                            <span className="uil-transfer-status-pill" data-active={importPlan.sidebarWillChange ? "true" : undefined}>
                              {t(
                                importPlan.sidebarWillChange
                                  ? "settings-ui-layout.transfer_import_will_update"
                                  : "settings-ui-layout.transfer_import_already_matches",
                              )}
                            </span>
                          </label>
                        )}
                        {parsedDoc.overview_prefs !== undefined && (
                          <label className="uil-transfer-check-row">
                            <input
                              type="checkbox"
                              data-testid="uil-import-opt-overview"
                              checked={importIncludeOverview}
                              onChange={(e) => setImportIncludeOverview(e.target.checked)}
                            />
                            <span className="uil-transfer-check-label">{t("settings-ui-layout.transfer_import_opt_overview")}</span>
                            <span className="uil-transfer-status-pill" data-active={importPlan.overviewWillChange ? "true" : undefined}>
                              {t(
                                importPlan.overviewWillChange
                                  ? "settings-ui-layout.transfer_import_will_update"
                                  : "settings-ui-layout.transfer_import_already_matches",
                              )}
                            </span>
                          </label>
                        )}
                      </div>
                    </div>
                  )}

                  {importPlan && (
                    <div className="uil-copy-stat-list" data-testid="uil-import-summary">
                      <div className="uil-copy-stat-row" data-import-stat="scopes">
                        <span className="uil-copy-stat-label">{t("settings-ui-layout.transfer_summary_scopes")}</span>
                        <span className="uil-copy-stat-val" data-tone={importPlan.changedScopeCount > 0 ? "accent" : "muted"}>
                          {t("settings-ui-layout.transfer_count_scopes", { count: importPlan.changedScopeCount })}
                        </span>
                      </div>
                      <div className="uil-copy-stat-row" data-import-stat="regions">
                        <span className="uil-copy-stat-label">{t("settings-ui-layout.transfer_summary_regions")}</span>
                        <span className="uil-copy-stat-val" data-tone={importPlan.changedRegionCount > 0 ? "accent" : "muted"}>
                          {t("settings-ui-layout.transfer_count_regions", { count: importPlan.changedRegionCount })}
                        </span>
                      </div>
                      <div className="uil-copy-stat-row" data-import-stat="changes">
                        <span className="uil-copy-stat-label">{t("settings-ui-layout.transfer_import_summary_changes")}</span>
                        <span className="uil-copy-stat-val" data-tone={importPlan.totalOperations > 0 ? "accent" : "muted"}>
                          {t("settings-ui-layout.transfer_count_changes", { count: importPlan.totalOperations })}
                          {importPlan.totalBatches > 1
                            ? ` · ${t("settings-ui-layout.transfer_import_summary_batches", { count: importPlan.totalBatches })}`
                            : ""}
                        </span>
                      </div>
                      {importPlan.skipped.length > 0 && (
                        <div className="uil-copy-stat-row" data-import-stat="skipped">
                          <span className="uil-copy-stat-label">{t("settings-ui-layout.transfer_import_summary_skipped")}</span>
                          <span className="uil-copy-stat-val" data-tone="warn">
                            {t("settings-ui-layout.transfer_count_items", { count: importPlan.skipped.length })}
                          </span>
                        </div>
                      )}
                    </div>
                  )}

                  {importPlan && importPlan.skipped.length > 0 && (
                    <div className="uil-transfer-skipped-wrap" data-testid="uil-import-skipped-section">
                      <div className="uil-copy-notice uil-copy-notice-warn">
                        <Icon name="info" size={13} className="shrink-0" />
                        <span>{t("settings-ui-layout.transfer_import_skipped_note")}</span>
                      </div>
                      {showSkippedDetails && (
                        <div id={skippedDetailsId} className="uil-copy-details" data-testid="uil-import-skipped-details">
                          <div className="uil-copy-detail-group">
                            <div className="uil-copy-detail-rows" role="list">
                              {importPlan.skipped.map((item, idx) => {
                                const label = skippedItemTitle(item);
                                return (
                                  <div
                                    key={`${item.scope}:${item.reason}:${item.regionId ?? ""}:${item.entryId ?? ""}:${idx}`}
                                    className="uil-copy-detail-row uil-transfer-skip-row"
                                    role="listitem"
                                    data-skip-reason={item.reason}
                                  >
                                    <span className="uil-copy-detail-main">
                                      <span className="uil-copy-detail-name">{label.primary}</span>
                                      {label.secondary && <span className="uil-copy-detail-region">{label.secondary}</span>}
                                    </span>
                                    <span className="uil-copy-detail-change">{skipReasonLabel(item.reason)}</span>
                                  </div>
                                );
                              })}
                            </div>
                          </div>
                        </div>
                      )}
                    </div>
                  )}

                  {readOnlyBlocksPublic && (
                    <div className="uil-copy-notice uil-copy-notice-warn" role="alert" data-testid="uil-import-readonly">
                      <Icon name="warning" size={13} className="shrink-0" />
                      <span>{t("settings-ui-layout.transfer_import_readonly")}</span>
                    </div>
                  )}

                  {importPlan && !importPlan.hasAnyChanges && (
                    <div className="uil-copy-notice" data-testid="uil-import-noop">
                      <Icon name="info" size={13} className="shrink-0" />
                      <span>{t("settings-ui-layout.transfer_import_noop")}</span>
                    </div>
                  )}

                  {importPlan && importPlan.hasAnyChanges && !readOnlyBlocksPublic && !executionReport && (
                    <div className="uil-restore-reassurance" data-testid="uil-import-reassurance">
                      <Icon name="undo" size={12} className="shrink-0" />
                      <span>{t("settings-ui-layout.transfer_import_reassurance")}</span>
                    </div>
                  )}

                  {executionReport && (
                    <div className="uil-history-report uil-transfer-report" role="alert" data-testid="uil-import-report">
                      <div className="uil-history-report-head">
                        <span className="uil-history-report-title">{t("settings-ui-layout.transfer_import_report_title")}</span>
                      </div>
                      <div className="uil-history-report-rows">
                        {executionReport.public.status !== "skipped" && (
                          <div className="uil-history-report-row" data-report-source="public">
                            <div className="uil-history-report-main">
                              <span className="uil-history-report-name">{t("settings-ui-layout.transfer_import_source_public")}</span>
                              <span
                                className="uil-history-report-badge"
                                data-outcome={statusBadgeTone(executionReport.public.status)}
                              >
                                {statusBadgeLabel(executionReport.public.status)}
                              </span>
                            </div>
                          </div>
                        )}
                        {executionReport.sidebar.status !== "skipped" && (
                          <div className="uil-history-report-row" data-report-source="sidebar">
                            <div className="uil-history-report-main">
                              <span className="uil-history-report-name">{t("settings-ui-layout.transfer_import_source_sidebar")}</span>
                              <span
                                className="uil-history-report-badge"
                                data-outcome={statusBadgeTone(executionReport.sidebar.status)}
                              >
                                {statusBadgeLabel(executionReport.sidebar.status)}
                              </span>
                            </div>
                          </div>
                        )}
                        {executionReport.overview.status !== "skipped" && (
                          <div className="uil-history-report-row" data-report-source="overview">
                            <div className="uil-history-report-main">
                              <span className="uil-history-report-name">{t("settings-ui-layout.transfer_import_source_overview")}</span>
                              <span
                                className="uil-history-report-badge"
                                data-outcome={statusBadgeTone(executionReport.overview.status)}
                              >
                                {statusBadgeLabel(executionReport.overview.status)}
                              </span>
                            </div>
                          </div>
                        )}
                      </div>
                    </div>
                  )}
                </>
              )}
            </div>

            <div className="uil-copy-dialog-footer uil-transfer-footer">
              {importPlan && importPlan.skipped.length > 0 ? (
                <DisclosureButton
                  open={showSkippedDetails}
                  onToggle={() => setShowSkippedDetails((v) => !v)}
                  testId="uil-import-skipped-toggle"
                  controls={skippedDetailsId}
                />
              ) : (
                <span />
              )}
              <div className="uil-copy-dialog-actions">
                <button
                  type="button"
                  className="uil-subtle-btn"
                  data-testid="uil-transfer-cancel"
                  disabled={importing}
                  onClick={handleClose}
                >
                  {t("settings-ui-layout.nav_group_cancel")}
                </button>
                <button
                  type="button"
                  className="uil-copy-confirm-btn"
                  data-testid="uil-import-confirm-btn"
                  disabled={!canConfirmImport}
                  onClick={() => void handleConfirmImport()}
                >
                  {importing
                    ? t("settings-ui-layout.transfer_import_applying")
                    : importPlan && importPlan.totalOperations > 0
                      ? t("settings-ui-layout.transfer_import_confirm_btn", { count: importChangeCount })
                      : t("settings-ui-layout.transfer_import_confirm_prefs_btn")}
                </button>
              </div>
            </div>
          </>
        )}
      </div>
    </div>
  );
}
