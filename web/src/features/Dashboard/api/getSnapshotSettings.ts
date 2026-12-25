import { useQuery, useQueryClient } from "@tanstack/react-query";

const getSnapshotSettings = async () => {
  const res = await fetch(`${process.env.API_ENDPOINT}/snapshots/settings`, {
    headers: {
      "Content-Type": "application/json",
    },
    method: "GET",
    credentials: "include",
  });
  const response = await res.json();
  if (!res.ok && res.status !== 200) {
    const error = new Error("could not create a snapshot");

    throw error;
  }

  return response;
};

export const useSnapshotSettings = () => {
  const queryClient = useQueryClient();
  const queryKey = ["getSnapshotSettings"];

  const queryResult = useQuery({
    queryFn: () => getSnapshotSettings(),
    queryKey,
  });
  // Expose the per-fetch sequence id (see useAppDownstream for rationale).
  const queryState = queryClient.getQueryState(queryKey);
  return {
    ...queryResult,
    dataUpdateCount: queryState?.dataUpdateCount ?? 0,
  };
};

export default { useSnapshotSettings };
