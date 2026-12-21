import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, unwrap, type Schemas } from "../../api/client";

export type MaintenanceWindow = Schemas["MaintenanceWindow"];

export const maintenanceKeys = {
  all: ["maintenance-windows"] as const,
  list: (ended: boolean) => ["maintenance-windows", "list", ended] as const,
};

// Windows are short lists that the API reads whole and pages by position.
const pages = 5;

export function useWindows(ended: boolean) {
  return useQuery({
    queryKey: maintenanceKeys.list(ended),
    queryFn: async ({ signal }) => {
      const windows: MaintenanceWindow[] = [];
      let cursor: string | undefined;
      for (let page = 0; page < pages; page++) {
        const answer = await unwrap(api.GET("/api/v1/maintenance-windows", { params: { query: { ended: ended || undefined, limit: 200, cursor } }, signal }));
        windows.push(...answer.maintenance_windows);
        cursor = answer.next_cursor;
        if (cursor === undefined) {
          break;
        }
      }
      return windows;
    },
    // An occurrence begins, and ends, without anyone doing anything.
    refetchInterval: 30_000,
  });
}

export interface NewWindow {
  matchers: Schemas["Matcher"][];
  starts_at?: string;
  ends_at?: string;
  /** How long each occurrence lasts, as the API writes durations. */
  duration?: string;
  repeat?: "daily" | "weekly" | null;
  repeat_until?: string;
  time_zone?: string;
  reason: string;
}

export function useCreateWindow() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (window: NewWindow) => unwrap(api.POST("/api/v1/maintenance-windows", { body: window })),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: maintenanceKeys.all }),
  });
}

export function useEndWindow() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (id: string) => unwrap(api.DELETE("/api/v1/maintenance-windows/{id}", { params: { path: { id } } })),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: maintenanceKeys.all }),
  });
}
