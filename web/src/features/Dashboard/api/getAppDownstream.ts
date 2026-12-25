import { isAwaitingResults } from "@src/utilities/utilities";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useSelectedApp } from "@features/App";
import { Downstream } from "@types";

export const getAppDownstream = async (
  appSlug: string
): Promise<Downstream | null> => {
  const res = await fetch(`${process.env.API_ENDPOINT}/app/${appSlug}`, {
    headers: {
      "Content-Type": "application/json",
    },
    credentials: "include",
    method: "GET",
  });

  if (!res.ok && res.status !== 200) {
    throw new Error(
      `an error occurred while fetching downstream for ${appSlug}`
    );
  }

  const appResponse = await res.json();
  return appResponse.downstream;
};

export const useAppDownstream = () => {
  const selectedApp = useSelectedApp();
  const queryClient = useQueryClient();
  const queryKey = ["getAppDownstream"];
  const queryResult = useQuery({
    queryFn: () => getAppDownstream(selectedApp?.slug || ""),
    queryKey,
    refetchInterval: (query) => {
      const downstream = query.state.data as Downstream | null | undefined;
      return downstream && !isAwaitingResults(downstream?.pendingVersions)
        ? false
        : 2000;
    },
  });
  // UseQueryResult exposes only dataUpdatedAt, a timestamp that can coalesce
  // fetches completing in the same millisecond; dataUpdateCount is the
  // per-fetch sequence id consumers need to fire side effects once per fetch.
  const queryState = queryClient.getQueryState(queryKey);
  return {
    ...queryResult,
    dataUpdateCount: queryState?.dataUpdateCount ?? 0,
  };
};

export default { useAppDownstream };
