package org.gioui;

import android.content.Context;
import android.net.ConnectivityManager;
import android.net.LinkAddress;
import android.net.LinkProperties;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.NetworkRequest;
import android.system.Os;
import android.system.OsConstants;

import java.net.InetAddress;
import java.nio.charset.StandardCharsets;

public final class PeerWifi extends ConnectivityManager.NetworkCallback {
    public static void start(Context context) {
        ConnectivityManager manager = context.getSystemService(ConnectivityManager.class);
        NetworkRequest request = new NetworkRequest.Builder()
                .addTransportType(NetworkCapabilities.TRANSPORT_WIFI)
                .addCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN)
                .build();
        // A newly enforced VPN can change this UID's binding permission even
        // when the same Wi-Fi network and link addresses remain visible.
        manager.registerDefaultNetworkCallback(new ConnectivityManager.NetworkCallback() {
            @Override public void onAvailable(Network network) { policyChanged(); }
            @Override public void onLost(Network network) { policyChanged(); }
        });
        // Observe accessible networks, including LANs without internet access.
        manager.registerNetworkCallback(request, new PeerWifi());
    }

    @Override public void onCapabilitiesChanged(Network network, NetworkCapabilities caps) {
        capabilities(network.getNetworkHandle(),
                caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) && !caps.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR),
                caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN),
                caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN));
    }

    @Override public void onLinkPropertiesChanged(Network network, LinkProperties props) {
        String iface = props.getInterfaceName();
        StringBuilder ips = new StringBuilder();
        for (LinkAddress link : props.getLinkAddresses()) {
            int unusable = OsConstants.IFA_F_TENTATIVE | OsConstants.IFA_F_DADFAILED | OsConstants.IFA_F_DEPRECATED;
            if ((link.getFlags() & unusable) == 0) {
                ips.append(link.getAddress().getHostAddress()).append('\n');
            }
        }
        StringBuilder dns = new StringBuilder();
        for (InetAddress server : props.getDnsServers()) {
            dns.append(server.getHostAddress()).append('\n');
        }
        addresses(network.getNetworkHandle(), iface == null ? 0 : Os.if_nametoindex(iface),
                (iface == null ? "" : iface).getBytes(StandardCharsets.UTF_8),
                ips.toString().getBytes(StandardCharsets.UTF_8), dns.toString().getBytes(StandardCharsets.UTF_8),
                props.isPrivateDnsActive() || props.getPrivateDnsServerName() != null);
    }

    @Override public void onBlockedStatusChanged(Network network, boolean blocked) {
        allowed(network.getNetworkHandle(), !blocked);
    }

    @Override public void onLost(Network network) {
        lost(network.getNetworkHandle());
    }

    private static native void policyChanged();
    private static native void capabilities(long handle, boolean wifi, boolean vpn, boolean notVpn);
    private static native void addresses(long handle, int ifindex, byte[] iface, byte[] addresses, byte[] dns, boolean privateDns);
    private static native void allowed(long handle, boolean allowed);
    private static native void lost(long handle);
}
