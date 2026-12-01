import { isAwaitingResults } from "@src/utilities/utilities";
import { useQuery } from "@tanstack/react-query";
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

export const useAppDownstream = (
  onSuccess: (data: Downstream) => void,
  onError: (data: { message: string }) => void
) => {
  const selectedApp = useSelectedApp();
  return useQuery({
    queryKey: ["getAppDownstream"],
    queryFn: async () => {
      try {
        const downstream = await getAppDownstream(selectedApp?.slug || "");
        onSuccess(downstream as Downstream);
        return downstream;
      } catch (err) {
        onError(err as Error);
        throw err;
      }
    },
    refetchInterval: (query) =>
      query.state.data && !isAwaitingResults(query.state.data?.pendingVersions)
        ? false
        : 2000,
  });
};

export default { useAppDownstream };
