import { useQuery } from "@tanstack/react-query";

async function getAdminConsoleUpdateStatus({
  apiEndpoint = process.env.API_ENDPOINT,
  slug,
}: {
  apiEndpoint?: string;
  slug: string;
}) {
  const response = await fetch(
    `${apiEndpoint}/app/${slug}/update-admin-console`,
    {
      headers: {
        Accept: "application/json",
        "Content-Type": "application/json",
      },
      credentials: "include",
      method: "GET",
    }
  );

  if (!response.ok) {
    throw new Error(
      `Error while trying to get Admin Console update status: ${response.status}`
    );
  }

  try {
    return await response.json();
  } catch (err) {
    if (err instanceof Error) {
      throw new Error(
        `Error while trying to unmarshal get admin update status: ${err.message}`
      );
    }
    throw new Error(`Error while trying to unmarshal get admin update status`);
  }
}

function useAdminConsoleUpdateStatus({ slug }: { slug: string }) {
  return useQuery({
    queryKey: ["getAdminConsoleUpdateStatus", slug],
    queryFn: async () => {
      try {
        return await getAdminConsoleUpdateStatus({ slug });
      } catch (err) {
        console.log(err);
        const message = err instanceof Error ? err.message : undefined;
        throw new Error(
          message ||
            "Error while trying to get Admin Console update status. Please try again."
        );
      }
    },
    // TODO: add refetch interval
  });
}

export { useAdminConsoleUpdateStatus };
