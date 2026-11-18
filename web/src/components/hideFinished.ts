import { useEffect, useState } from "react";
import { ALL_STATUSES, FINISHED_STATUSES, type Status } from "../types";

const STORE_KEY = "cpmigrate.hideFinished";

/** The "Hide finished" switch, remembered per browser and shared by the tabs. */
export function useHideFinished(): [boolean, (v: boolean) => void] {
  const [hide, setHide] = useState(() => {
    try {
      return localStorage.getItem(STORE_KEY) === "1";
    } catch {
      return false;
    }
  });
  useEffect(() => {
    try {
      localStorage.setItem(STORE_KEY, hide ? "1" : "0");
    } catch {
      /* private window: not remembered */
    }
  }, [hide]);
  return [hide, setHide];
}

/**
 * The status filter for the jobs API with finished jobs left out. An empty
 * list means "every status", so hiding turns it into every unfinished one.
 */
export function withoutFinished(statuses: Status[], hide: boolean): Status[] {
  if (!hide) return statuses;
  return (statuses.length ? statuses : ALL_STATUSES).filter((s) => !FINISHED_STATUSES.includes(s));
}
