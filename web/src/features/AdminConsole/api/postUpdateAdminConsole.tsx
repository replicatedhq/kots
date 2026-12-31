import { useMutation } from "@tanstack/react-query";

async function postUpdateAdminConsole({
  apiEndpoint = process.env.API_ENDPOINT,
  slug,
  sequence,
}: {
  apiEndpoint?: string;
  slug: string;
  sequence: string;
}) {
  const response = await fetch(
    `${apiEndpoint}/app/${slug}/sequence/${sequence}/update-console`,
    {
      headers: {
        Accept: "application/json",
        "Content-Type": "application/json",
      },
      credentials: "include",
      method: "POST",
    }
  );

  if (!response.ok) {
    throw new Error(
      `Error while trying to update Admin Console: ${response.status}`
    );
  }

  try {
    return await response.json();
  } catch (err) {
    if (err instanceof Error) {
      throw new Error(
        `Error while trying to unmarshal update Admin Console response: ${err.message}`,
        { cause: err }
      );
    }
    throw new Error(
      `Error while trying to unmarshal update Admin Console response`,
      { cause: err }
    );
  }
}

function useUpdateAdminConsole({
  slug,
  sequence,
}: {
  slug: string;
  sequence: string;
}) {
  // TODO: add refetching behavior that uses getAdminConsoleUpdateStatus
  return useMutation({
    mutationFn: () =>
      postUpdateAdminConsole({
        slug,
        sequence,
      }),
    onError: (err: Error) => {
      console.log(err);
      throw new Error(
        err.message ||
          "Error while trying to update Admin Console. Please try again."
      );
    },
    onSuccess: () => {
      // TODO: delete getKotsUpdateStatus query
    },
  });
}

export { useUpdateAdminConsole };
