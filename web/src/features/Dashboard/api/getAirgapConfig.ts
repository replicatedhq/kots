import { useQuery } from "@tanstack/react-query";
import { useSelectedApp } from "@features/App";

export const getAirgapConfig = async (appSlug: string): Promise<number> => {
  const configUrl = `${process.env.API_ENDPOINT}/app/${appSlug}/airgap/config`;

  let simultaneousUploads = 3;

  const res = await fetch(configUrl, {
    method: "GET",
    headers: {
      "Content-Type": "application/json",
    },
    credentials: "include",
  });
  const response = await res.json();
  if (res.ok) {
    simultaneousUploads = response.simultaneousUploads;

    return simultaneousUploads;
  } else {
    throw new Error(response.error);
  }
};

export const useAirgapConfig = (
  onSuccess: (simultaneousUploads: number) => void
) => {
  const selectedApp = useSelectedApp();
  return useQuery({
    queryKey: ["getAirgapConfig"],
    queryFn: async () => {
      try {
        const simultaneousUploads = await getAirgapConfig(
          selectedApp?.slug || ""
        );
        onSuccess(simultaneousUploads);
        return simultaneousUploads;
      } catch (err) {
        console.log(err);
        throw err;
      }
    },
    enabled: false,
  });
};

export default { useAirgapConfig };
