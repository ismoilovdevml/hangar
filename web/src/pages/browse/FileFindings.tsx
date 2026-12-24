import { useState } from 'react';
import { flatItems, useComponentAssets } from '../../api/catalog';
import type { ComponentDetail, ModelScan } from '../../api/types';
import { Panel } from '../../components/Panel';
import { Pill } from '../../components/Pill';
import { embeddedLibraries, fileName, scanVerdict, splitCoordinate, unsafeFiles } from '../../lib/modelScan';

/** Embedded libraries listed before "Show all". */
const SHOWN = 8;

interface ScannedFile {
  path: string;
  scan?: ModelScan;
}

/** The model files of a version with their scan, unsafe ones first. */
function scannedFiles(c: ComponentDetail, assets: { path: string; model_scan?: ModelScan }[]): ScannedFile[] {
  const out = new Map<string, ScannedFile>();
  for (const a of assets) if (a.model_scan) out.set(a.path, { path: a.path, scan: a.model_scan });
  // The component lists its unsafe files even before (or without) their assets.
  for (const p of unsafeFiles(c)) if (!out.has(p)) out.set(p, { path: p });
  const unsafe = (f: ScannedFile) => !f.scan || scanVerdict(f.scan).unsafe;
  return [...out.values()].sort((a, b) => Number(unsafe(b)) - Number(unsafe(a)) || a.path.localeCompare(b.path));
}

/**
 * What the scan of the model files found when they were uploaded (MLflow):
 * which ones run code when loaded and what they import. A file that is
 * unsafe to load says so in words.
 */
export function ModelScanPanel({ c }: { c: ComponentDetail }) {
  const assets = useComponentAssets(c.id);
  const files = scannedFiles(c, flatItems(assets.data));
  if (files.length === 0) return null;
  const unsafe = files.filter((f) => !f.scan || scanVerdict(f.scan).unsafe).length;
  return (
    <Panel title="Model scan" titleId="model-scan-title" className="file-findings">
      <p className={unsafe ? 'form-error' : 'meta'}>
        {unsafe
          ? `${unsafe === 1 ? '1 file is' : `${unsafe} files are`} unsafe to load: loading runs code someone could have put there.`
          : 'No file runs code beyond tensors and arrays when it is loaded.'}
      </p>
      <ul className="file-findings__list">
        {files.map((f) => {
          const v = f.scan
            ? scanVerdict(f.scan)
            : { tone: 'bad' as const, label: 'Unsafe to load', detail: 'Loading it runs code beyond what tensors and arrays need.' };
          return (
            <li key={f.path} className="file-findings__item">
              <span className="file-findings__name">
                <span className="facts__mono" title={f.path}>
                  {fileName(f.path)}
                </span>
                <Pill tone={v.tone}>{v.label}</Pill>
              </span>
              <span className="meta">{v.detail}</span>
              {f.scan && f.scan.imports.length > 0 && (
                <details className="file-findings__imports">
                  <summary>
                    {f.scan.imports.length} {f.scan.imports.length === 1 ? 'import' : 'imports'}
                  </summary>
                  <ul>
                    {f.scan.imports.map((i) => (
                      <li key={i} className="facts__mono">
                        {i}
                        {f.scan!.unsafe.includes(i) && <span className="meta"> · runs code</span>}
                      </li>
                    ))}
                  </ul>
                </details>
              )}
            </li>
          );
        })}
      </ul>
      <p className="meta">Scanned when uploaded. The repository&apos;s pickle setting decides whether such files are refused.</p>
    </Panel>
  );
}

/** The libraries shaded into a Maven fat JAR, each checked for vulnerabilities like the JAR itself. */
export function EmbeddedLibrariesPanel({ c }: { c: ComponentDetail }) {
  const [all, setAll] = useState(false);
  const libs = embeddedLibraries(c);
  if (libs.length === 0) return null;
  const shown = all ? libs : libs.slice(0, SHOWN);
  return (
    <Panel title={`Embedded libraries (${libs.length})`} titleId="embedded-title" className="file-findings">
      <p className="meta">Packaged inside this JAR. Each is checked for known vulnerabilities, and its findings count for this version.</p>
      <ul className="file-findings__list" aria-labelledby="embedded-title">
        {shown.map((gav) => {
          const { ga, version } = splitCoordinate(gav);
          return (
            <li key={gav} className="file-findings__lib">
              <span className="facts__mono facts__break">{ga}</span>
              {version && <span className="meta facts__mono">{version}</span>}
            </li>
          );
        })}
      </ul>
      {libs.length > SHOWN && (
        <button type="button" className="link-button" aria-expanded={all} onClick={() => setAll(!all)}>
          {all ? 'Show fewer' : `Show all ${libs.length}`}
        </button>
      )}
    </Panel>
  );
}
