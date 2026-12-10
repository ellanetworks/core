// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

import { Routes, Route, Navigate } from "react-router-dom";
import AuthLayout from "./layouts/AuthLayout";
import CoreLayout from "./layouts/CoreLayout";
import Home from "./pages/Home";
import Login from "./pages/Login";
import Initialize from "./pages/Initialize";
import Dashboard from "./pages/Dashboard";
import Subscribers from "./pages/Subscribers";
import SubscriberDetail from "./pages/SubscriberDetail";
import RoamerDetail from "./pages/RoamerDetail";
import RadiosList from "./pages/radios/RadiosList";
import RadioEvents from "./pages/radios/RadioEvents";
import RadioDetail from "./pages/RadioDetail";
import Profiles from "./pages/Profiles";
import ProfileDetail from "./pages/ProfileDetail";
import PolicyDetail from "./pages/PolicyDetail";
import Networking from "./pages/Networking";
import DataNetworksTab from "./pages/networking/DataNetworksTab";
import SlicesTab from "./pages/networking/SlicesTab";
import InterfacesTab from "./pages/networking/InterfacesTab";
import RoutesTab from "./pages/networking/RoutesTab";
import BGPTab from "./pages/networking/BGPTab";
import FlowAccountingTab from "./pages/networking/FlowAccountingTab";
import DataNetworkDetail from "./pages/DataNetworkDetail";
import Integrations from "./pages/Integrations";
import IMSTab from "./pages/integrations/IMSTab";
import SMSTab from "./pages/integrations/SMSTab";
import UPFsTab from "./pages/integrations/UPFsTab";
import RoamingTab from "./pages/integrations/RoamingTab";
import Operator from "./pages/Operator";
import Users from "./pages/Users";
import UserDetail from "./pages/UserDetail";
import SingleSignOn from "./pages/SingleSignOn";
import Profile from "./pages/Profile";
import AuditLogs from "./pages/AuditLogs";
import BackupRestore from "./pages/BackupRestore";
import Cluster from "./pages/Cluster";
import ClusterJoin from "./pages/ClusterJoin";
import Traffic from "./pages/Traffic";
import RequireAdmin from "./components/RequireAdmin";

export default function AppRouter() {
  return (
    <Routes>
      <Route index element={<Home />} />

      <Route element={<AuthLayout />}>
        <Route path="login" element={<Login />} />
        <Route path="initialize" element={<Initialize />} />
        <Route path="initialize/join" element={<ClusterJoin />} />
      </Route>

      <Route element={<CoreLayout />}>
        <Route path="dashboard" element={<Dashboard />} />
        <Route path="subscribers" element={<Subscribers />} />
        <Route path="subscribers/roamers" element={<Subscribers />} />
        <Route path="subscribers/roamers/:imsi" element={<RoamerDetail />} />
        <Route path="subscribers/:imsi" element={<SubscriberDetail />} />
        <Route path="radios" element={<RadiosList />} />
        <Route path="radios/events" element={<RadioEvents />} />
        <Route path="radios/:ref" element={<RadioDetail />} />
        <Route path="profiles" element={<Profiles />} />
        <Route path="profiles/:name" element={<ProfileDetail />} />
        <Route
          path="profiles/:profileName/policies/:policyName"
          element={<PolicyDetail />}
        />
        <Route path="policies" element={<Navigate to="/profiles" replace />} />
        <Route
          path="policies/:name"
          element={<Navigate to="/profiles" replace />}
        />
        <Route path="networking" element={<Networking />}>
          <Route index element={<Navigate to="data-networks" replace />} />
          <Route path="data-networks" element={<DataNetworksTab />} />
          <Route path="slices" element={<SlicesTab />} />
          <Route path="interfaces" element={<InterfacesTab />} />
          <Route path="routes" element={<RoutesTab />} />
          <Route path="bgp" element={<BGPTab />} />
          <Route path="flow-accounting" element={<FlowAccountingTab />} />
        </Route>
        <Route
          path="networking/data-networks/:name"
          element={<DataNetworkDetail />}
        />
        <Route path="integrations" element={<Integrations />}>
          <Route index element={<Navigate to="ims" replace />} />
          <Route
            path="overview"
            element={<Navigate to="/integrations/ims" replace />}
          />
          <Route path="ims" element={<IMSTab />} />
          <Route path="sms" element={<SMSTab />} />
          <Route path="upfs" element={<UPFsTab />} />
          <Route path="roaming" element={<RoamingTab />} />
        </Route>
        <Route path="operator" element={<Operator />} />
        <Route element={<RequireAdmin />}>
          <Route path="users" element={<Users />} />
          <Route path="users/:email" element={<UserDetail />} />
          <Route path="single-sign-on" element={<SingleSignOn />} />
          <Route path="audit-logs" element={<AuditLogs />} />
          <Route path="backup-restore" element={<BackupRestore />} />
          <Route path="cluster" element={<Cluster />} />
          <Route path="cluster/join" element={<ClusterJoin />} />
        </Route>
        <Route path="profile" element={<Profile />} />
        <Route path="traffic/usage" element={<Traffic />} />
        <Route path="traffic/flows" element={<Traffic />} />
        <Route
          path="traffic"
          element={<Navigate to="/traffic/usage" replace />}
        />
        <Route
          path="usage"
          element={<Navigate to="/traffic/usage" replace />}
        />
        <Route
          path="flow-reports"
          element={<Navigate to="/traffic/flows" replace />}
        />
      </Route>

      {/* Catch-all redirect */}
      <Route path="*" element={<Navigate to="/" replace />} />
    </Routes>
  );
}
