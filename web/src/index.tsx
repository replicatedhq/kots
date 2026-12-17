import { createRoot } from "react-dom/client";
import { BrowserRouter, Route, Routes } from "react-router-dom";
import ReplicatedErrorBoundary from "./components/shared/ErrorBoundary";
import { UpgradeService } from "@components/upgrade_service/UpgradeService";
import { Root } from "./Root";

import { Tooltip } from "react-tooltip";

// scss
import "./scss/index.scss";
// tailwind
import "./index.css";

const container = document.getElementById("app");
if (!container) {
  throw new Error("No container found");
}

const root = createRoot(container); // createRoot(container!) if you use TypeScript

root.render(
  <BrowserRouter>
    <Tooltip id="replicated-tooltip" className="replicated-tooltip" />
    <Tooltip id="disable-deployment-tooltip" />
    <Routes>
      <Route path="/upgrade-service/*" element={<UpgradeService />} />
      <Route
        path="/*"
        element={
          <ReplicatedErrorBoundary>
            <Root />
          </ReplicatedErrorBoundary>
        }
      />
    </Routes>
  </BrowserRouter>
);
