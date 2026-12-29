import { useQuery } from "@tanstack/react-query";
import { Metadata } from "@types";

async function getMetadata({
  apiEndpoint = process.env.API_ENDPOINT,
  _fetch = fetch,
}: {
  apiEndpoint?: string;
  _fetch?: typeof fetch;
} = {}): Promise<Metadata> {
  try {
    const res = await _fetch(`${apiEndpoint}/metadata`, {
      headers: {
        "Content-Type": "application/json",
      },
      credentials: "include",
      method: "GET",
    });
    return await res.json();
  } catch (err) {
    throw Error(err);
  }
}

function useMetadata({ _getMetadata = getMetadata } = {}) {
  return useQuery({
    queryKey: ["metadata"],
    queryFn: () => _getMetadata(),
    staleTime: Infinity,
  });
}

export { getMetadata, useMetadata };
