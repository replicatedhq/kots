import { useQuery } from "@tanstack/react-query";
import { useSelectedApp } from "@features/App";

export interface UpdateStatusResponse {
  currentMessage: string;
  status: string;
}

const getUpdateDownloadStatus = async (
  appSlug: string
): Promise<UpdateStatusResponse> => {
  const res = await fetch(
    `${process.env.API_ENDPOINT}/app/${appSlug}/task/updatedownload`,
    {
      headers: {
        "Content-Type": "application/json",
      },
      credentials: "include",
      method: "GET",
    }
  );

  if (!res.ok) {
    throw new Error("failed to get rewrite status");
  }
  const appResponse = await res.json();

  return appResponse;
};

export const useUpdateDownloadStatus = (isBundleUploading: boolean) => {
  const selectedApp = useSelectedApp();

  return useQuery({
    queryFn: () => getUpdateDownloadStatus(selectedApp?.slug || ""),
    queryKey: ["getUpdateStatus"],
    refetchInterval: (query) => {
      const data = query.state.data as UpdateStatusResponse | undefined;
      return data?.status !== "running" && !isBundleUploading ? false : 1000;
    },
  });
};

export default { useUpdateDownloadStatus };
