/**
 * Scala artifacts are published once per Scala version, the version a
 * suffix of the artifact id: etl_2.12, etl_2.13 and etl_3 are one library.
 */
const SUFFIX = /^(.+)_(2\.1[0-3]|3)$/;

/** The library and Scala version of a cross-built artifact id, or null. */
export function scalaBuild(artifactId: string): { base: string; scala: string } | null {
  const m = SUFFIX.exec(artifactId);
  return m ? { base: m[1]!, scala: m[2]! } : null;
}

/** Scala versions in release order, for "also built for 2.12 · 3". */
export const compareScala = (a: string, b: string) => {
  const [am = 0, an = 0] = a.split('.').map(Number);
  const [bm = 0, bn = 0] = b.split('.').map(Number);
  return am - bm || an - bn;
};
