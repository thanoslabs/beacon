import type { UseQueryResult } from "@tanstack/react-query";
import { useEffect, type ReactNode } from "react";
import { useLocation } from "react-router";
import { ErrorNotice, Loading, PageHead, Provisioned, useTitle } from "../../app/ui";

/**
 * A page of what the configuration files define: its heading, the notice
 * that it is managed in the files, and the states of loading it. Such a
 * page has nothing that can be pressed to change anything.
 */
export function ConfigurationPage<T>({
  title,
  query,
  ready = true,
  children,
}: {
  title: string;
  query: UseQueryResult<T>;
  /** Whether the rest of what the page shows has come, when it asks more than query. */
  ready?: boolean;
  children: (data: T) => ReactNode;
}) {
  useTitle(title);
  useScrollToHash(query.data !== undefined && ready);
  return (
    <div className="page">
      <PageHead title={title} />
      <Provisioned />
      {query.data === undefined && query.isPending && <Loading />}
      {query.data === undefined && query.isError && <ErrorNotice error={query.error} onRetry={() => void query.refetch()} />}
      {query.data !== undefined && children(query.data)}
    </div>
  );
}

/** Name and value pairs such as labels, as text. */
export function Pairs({ pairs, operator = "=" }: { pairs: Record<string, string>; operator?: string }) {
  const names = Object.keys(pairs).sort();
  return (
    <span className="matchers">
      {names.map((name) => (
        <code key={name} className="matcher">
          {name}
          {operator}
          {JSON.stringify(pairs[name])}
        </code>
      ))}
    </span>
  );
}

/**
 * Brings the object that the address names after # into view once the page
 * shows it, as a link from the search does: #team-platform.
 */
export function useScrollToHash(ready: boolean): void {
  const { hash } = useLocation();
  useEffect(() => {
    if (!ready || hash === "") {
      return;
    }
    let id: string;
    try {
      id = decodeURIComponent(hash.slice(1));
    } catch {
      // A # that is not encoded right names nothing.
      return;
    }
    // After the frame has scrolled the new page to its top.
    const frame = requestAnimationFrame(() => {
      document.getElementById(id)?.scrollIntoView({ block: "start" });
    });
    return () => cancelAnimationFrame(frame);
  }, [ready, hash]);
}
