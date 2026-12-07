package dev.uberdever.muhdisk.nativeapp;

import android.content.Context;
import android.net.ConnectivityManager;
import android.net.IpPrefix;
import android.net.LinkProperties;
import android.net.LinkAddress;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.RouteInfo;
import android.os.Build;
import java.net.Inet6Address;
import java.net.InetAddress;
import java.util.ArrayList;

/** Snapshot a local network and its on-link routes for one scheduler attempt. */
public final class ScheduledLAN {
    private static String routes(ConnectivityManager manager, Network network) {
        if (network == null) return "";
        NetworkCapabilities caps = manager.getNetworkCapabilities(network);
        if (caps == null || !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN)
                || caps.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR)
                || !(caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI)
                     || caps.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET))) return "";
        LinkProperties lp = manager.getLinkProperties(network);
        if (lp == null || lp.getInterfaceName() == null) return "";
        StringBuilder prefixes = new StringBuilder();
        for (RouteInfo route : lp.getRoutes()) {
            IpPrefix destination = route.getDestination();
            if ((Build.VERSION.SDK_INT < 33 || route.getType() == RouteInfo.RTN_UNICAST)
                    && !route.hasGateway()
                    && destination.getPrefixLength() > 0) {
                prefixes.append(' ').append(destination.toString());
            }
        }
        if (prefixes.length() == 0) return "";
        String zone = lp.getInterfaceName();
        for (LinkAddress link : lp.getLinkAddresses()) {
            InetAddress ip = link.getAddress();
            if (ip.isLinkLocalAddress() && ip instanceof Inet6Address) {
                int index = ((Inet6Address) ip).getScopeId();
                if (index != 0) zone = Integer.toString(index);
            }
        }
        for (InetAddress ip : lp.getDnsServers()) {
            prefixes.append(" dns=").append(ip.getHostAddress());
        }
        return network.getNetworkHandle() + " " + zone + prefixes;
    }

    public static String snapshot(Context context) {
        ConnectivityManager manager = context.getSystemService(ConnectivityManager.class);
        Network active = manager.getActiveNetwork();
        if (active != null) {
            NetworkCapabilities caps = manager.getNetworkCapabilities(active);
            // Keep automatic jobs inside the active VPN policy.
            if (caps == null || caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN)) return "";
        }
        // A Wi-Fi LAN can lack internet access while mobile data is the default.
        ArrayList<String> links = new ArrayList<>();
        String preferred = routes(manager, active);
        if (!preferred.isEmpty()) links.add(preferred);
        for (Network network : manager.getAllNetworks()) {
            if (network.equals(active)) continue;
            String result = routes(manager, network);
            if (!result.isEmpty()) links.add(result);
        }
        return String.join("\n", links);
    }
}
