import { Link } from '@tanstack/react-router';
import { useSearch } from '../../api/catalog';
import { compareScala, scalaBuild } from '../../lib/scala';

/**
 * The other Scala versions a cross-built Maven artifact (etl_2.13) is
 * published for in the same repository: one library, one artifact per
 * Scala version.
 */
export function ScalaBuilds({ repo, namespace, name }: { repo: string; namespace?: string; name: string }) {
  const build = scalaBuild(name);
  const search = useSearch(build ? `${build.base}_ repo:${repo} format:maven` : '', 'relevance');
  if (!build) return null;
  const others = new Map<string, string>();
  for (const hit of search.data?.pages.flatMap((p) => p.items) ?? []) {
    const b = hit.name ? scalaBuild(hit.name) : null;
    if (b && b.base === build.base && b.scala !== build.scala && (hit.namespace ?? '') === (namespace ?? '')) others.set(b.scala, hit.name!);
  }
  const sorted = [...others.keys()].sort(compareScala);
  return (
    <p className="pkg-head__scala meta">
      Built for Scala {build.scala}
      {sorted.length > 0 && (
        <>
          {' '}
          · also for{' '}
          {sorted.map((s, i) => (
            <span key={s}>
              {i > 0 && ', '}
              <Link to="/browse" search={{ repo, ns: namespace || undefined, name: others.get(s)! }} className="link-strong">
                {s}
              </Link>
            </span>
          ))}
        </>
      )}
    </p>
  );
}
