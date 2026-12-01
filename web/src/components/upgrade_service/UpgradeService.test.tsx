/**
 * @jest-environment jest-fixed-jsdom
 */

import { http, HttpResponse } from "msw";
import { setupServer } from "msw/node";
import { render } from "@testing-library/react";
import { UpgradeService } from "./UpgradeService";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { getSlug } from "@src/utilities/test-utils";

describe("UpgradeService", () => {
  const api = "http://test-api";

  it("Loading screen is present", async () => {
    const { getByText } = render(
      <MemoryRouter
        initialEntries={[`/upgrade-service/app/${getSlug(expect)}`]}
      >
        <Routes>
          <Route path="/upgrade-service/*" element={<UpgradeService />} />
        </Routes>
      </MemoryRouter>
    );

    expect(getByText("Checking required steps...")).toBeDefined();
  });

  describe("Initial state request", () => {
    const server = setupServer();

    // Override the API url used by the query
    beforeAll(() => {
      process.env.API_ENDPOINT = api;
      // msw v3 resolves handlers at the network I/O layer; restore the real
      // fetch saved by jest-setup so interception works (the global jest mock
      // returns canned responses without I/O, so no handler ever fires).
      // @ts-ignore
      global.fetch = globalThis.__realFetch;
      server.listen();
    });

    // Restore the API_ENDPOINT env var and close the interceptor
    afterAll(() => {
      process.env.API_ENDPOINT = undefined;
      server.close();
    });

    afterEach(() => {
      // Remove any handlers added
      // in individual tests (runtime handlers).
      server.resetHandlers();
    });

    it("We get routed to the config section if the initial request succeeds and the app is configurable", async () => {
      const slug = getSlug(expect);
      server.use(
        http.get(`${api}/upgrade-service/app/${slug}`, () => {
          return HttpResponse.json({
            isConfigurable: true,
            hasPreflight: false,
          });
        }),
        http.get(`${api}/apps`, () => {
          return HttpResponse.json({
            apps: [],
          });
        }),
        http.get(`${api}/upgrade-service/app/${slug}/config`, () => {
          return HttpResponse.json({
            config: {},
          });
        })
      );

      const { findByTestId } = render(
        <MemoryRouter initialEntries={[`/upgrade-service/app/${slug}`]}>
          <Routes>
            <Route path="/upgrade-service/*" element={<UpgradeService />} />
          </Routes>
        </MemoryRouter>
      );

      await findByTestId("config-area");
    });

    it("We get routed to the preflight section if the initial request succeeds and the app is not configurable", async () => {
      const slug = getSlug(expect);
      server.use(
        http.get(`${api}/upgrade-service/app/${slug}`, () => {
          return HttpResponse.json({
            isConfigurable: false,
            hasPreflight: true,
          });
        }),
        http.get(`${api}/apps`, () => {
          return HttpResponse.json({
            apps: [],
          });
        }),
        http.get(`${api}/upgrade-service/app/${slug}/preflight/result`, () => {
          return HttpResponse.json({
            preflightResult: {
              result: {
                results: [],
                errors: []
              },
              skipped: false
            },
            preflightProgress: {}
          });
        })
      );

      const { findByTestId, getByText } = render(
        <MemoryRouter initialEntries={[`/upgrade-service/app/${slug}`]}>
          <Routes>
            <Route path="/upgrade-service/*" element={<UpgradeService />} />
          </Routes>
        </MemoryRouter>
      );

      await findByTestId("preflight-check-area");

      expect(getByText("Back: Config")).toBeDisabled();
    });

    it("We get routed to the confirm and deploy section if the initial request succeeds and the app is not configurable and doesn't have preflights", async () => {
      const slug = getSlug(expect);
      server.use(
        http.get(`${api}/upgrade-service/app/${slug}`, () => {
          return HttpResponse.json({
            isConfigurable: false,
            hasPreflight: false,
          });
        }),
        http.get(`${api}/apps`, () => {
          return HttpResponse.json({
            apps: [],
          });
        }),
        http.get(`${api}/upgrade-service/app/${slug}/preflight/result`, () => {
          return HttpResponse.json({
            preflightResult: {
              result: {
                results: [],
                errors: []
              },
              skipped: false
            },
            preflightProgress: {}
          });
        })
      );

      const { findByTestId, getByText } = render(
        <MemoryRouter initialEntries={[`/upgrade-service/app/${slug}`]}>
          <Routes>
            <Route path="/upgrade-service/*" element={<UpgradeService />} />
          </Routes>
        </MemoryRouter>
      );

      await findByTestId("deploy-and-confirm-area");

      expect(getByText("Back: Config")).toBeDisabled();
    });

    it("We show an error if the get info request fails", async () => {
      const slug = getSlug(expect);
      server.use(
        http.get(`${api}/upgrade-service/app/${slug}`, () => {
          return new HttpResponse("Not found", { status: 404 });
        }),
        http.get(`${api}/apps`, () => {
          return HttpResponse.json({
            apps: [],
          });
        })
      );

      const { findByText } = render(
        <MemoryRouter initialEntries={[`/upgrade-service/app/${slug}`]}>
          <Routes>
            <Route path="/upgrade-service/*" element={<UpgradeService />} />
          </Routes>
        </MemoryRouter>
      );

      await findByText("Encountered an error");
    });
  });
});
