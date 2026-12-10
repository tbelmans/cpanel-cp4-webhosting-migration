import { useEffect, useRef, useState, type ReactNode } from "react";
import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import type { Job, Status } from "../types";
import { FINISHED_STATUSES } from "../types";
import { useToast } from "./Toasts";

export interface Column {
  key: string;
  header: string;
  render: (j: Job) => ReactNode;
  className?: string;
}

const PAGE = 50;

/** A paged, polled table of jobs; rows open the detail drawer. */
export function JobsTable({
  statuses,
  search,
  server,
  selected,
  removed,
  manySites,
  selectable,
  columns,
  onOpen,
  empty,
}: {
  statuses: Status[];
  search?: string;
  /** Only jobs of this source server ("-" = unknown server). */
  server?: string;
  /** Only selected (true) or unselected (false) jobs. */
  selected?: boolean;
  /** Only removed jobs. */
  removed?: boolean;
  /** Only accounts with more sites than a CP4 project holds. */
  manySites?: boolean;
  /** Adds a checkbox column that marks jobs as cleared for migration. */
  selectable?: boolean;
  columns: Column[];
  onOpen: (id: number) => void;
  empty: string;
}) {
  const qc = useQueryClient();
  const toast = useToast();
  const [page, setPage] = useState(0);
  const key = [statuses.join(","), search ?? "", server ?? "", String(selected), String(removed), String(manySites)].join("|");
  const [lastKey, setLastKey] = useState(key);
  if (key !== lastKey) {
    setLastKey(key);
    setPage(0);
  }
  const q = useQuery({
    queryKey: ["jobs", statuses, search ?? "", server ?? "", selected, removed, manySites, page],
    queryFn: () => api.jobs({ status: statuses, q: search, server, selected, removed, manySites, limit: PAGE, offset: page * PAGE }),
    placeholderData: keepPreviousData,
  });
  const total = q.data?.total ?? 0;
  const pages = Math.max(1, Math.ceil(total / PAGE));

  const select = useMutation({
    mutationFn: (v: { ids: number[]; selected: boolean }) => api.select(v),
    onSuccess: () => qc.invalidateQueries(),
    onError: (e: Error) => toast("error", e.message),
  });
  const rows = q.data?.jobs ?? [];
  // A finished account has nothing left to select it for.
  const tickable = rows.filter((j) => !FINISHED_STATUSES.includes(j.status));
  const onPage = tickable.filter((j) => j.selected).length;
  const allOn = tickable.length > 0 && onPage === tickable.length;
  const headerBox = useRef<HTMLInputElement>(null);
  useEffect(() => {
    if (headerBox.current) headerBox.current.indeterminate = onPage > 0 && !allOn;
  }, [onPage, allOn]);
  const cols: Column[] = selectable
    ? [
        {
          key: "__select",
          header: "",
          className: "check",
          render: (j) => (
            <input
              type="checkbox"
              aria-label={`Migrate ${j.domain}`}
              title={FINISHED_STATUSES.includes(j.status) ? "Finished: nothing left to select it for" : undefined}
              checked={j.selected}
              disabled={select.isPending || FINISHED_STATUSES.includes(j.status)}
              onClick={(e) => e.stopPropagation()}
              onChange={(e) => select.mutate({ ids: [j.id], selected: e.target.checked })}
            />
          ),
        },
        ...columns,
      ]
    : columns;

  return (
    <div>
      {q.isError && <div className="inline-error">Could not load jobs: {(q.error as Error).message}</div>}
      <div className="table-wrap">
        <table>
          <thead>
            <tr>
              {cols.map((c) => (
                <th key={c.key} className={c.className}>
                  {c.key === "__select" ? (
                    <input
                      ref={headerBox}
                      type="checkbox"
                      aria-label="Select all on this page"
                      title="Select all on this page"
                      checked={allOn}
                      disabled={tickable.length === 0 || select.isPending}
                      onChange={(e) => select.mutate({ ids: tickable.map((j) => j.id), selected: e.target.checked })}
                    />
                  ) : (
                    c.header
                  )}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {q.data?.jobs.map((j) => (
              <tr key={j.id} onClick={() => onOpen(j.id)} className={j.selected && selectable ? "clickable row-selected" : "clickable"}>
                {cols.map((c) => (
                  <td key={c.key} className={c.className}>
                    {c.render(j)}
                  </td>
                ))}
              </tr>
            ))}
            {q.data && q.data.jobs.length === 0 && (
              <tr>
                <td colSpan={cols.length} className="empty">
                  {empty}
                </td>
              </tr>
            )}
            {q.isLoading && (
              <tr>
                <td colSpan={cols.length} className="empty">
                  Loading…
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </div>
      <div className="pager">
        <span>
          {total} job{total === 1 ? "" : "s"}
        </span>
        <button onClick={() => setPage((p) => Math.max(0, p - 1))} disabled={page === 0}>
          ‹ Prev
        </button>
        <span>
          Page {page + 1} / {pages}
        </span>
        <button onClick={() => setPage((p) => p + 1)} disabled={page + 1 >= pages}>
          Next ›
        </button>
      </div>
    </div>
  );
}

/** Stops a click on a control inside a row from also opening the drawer. */
export function Stop({ children }: { children: ReactNode }) {
  return (
    <div className="row-actions" onClick={(e) => e.stopPropagation()}>
      {children}
    </div>
  );
}
