package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"

	"gopkg.in/yaml.v3"
)

const ResourceAPIVersion = "onecat.dev/v1alpha1"

type Resources struct {
	Gateways map[string]Gateway
	Routes   map[string]Route
	refs     []ResourceRef
}

type ResourceRef struct {
	Kind string
	Name string
}

type objectMeta struct {
	Name string `yaml:"name"`
}

type gatewayResource struct {
	APIVersion string     `yaml:"apiVersion"`
	Kind       string     `yaml:"kind"`
	Metadata   objectMeta `yaml:"metadata"`
	Spec       Gateway    `yaml:"spec"`
}

type routeResource struct {
	APIVersion string     `yaml:"apiVersion"`
	Kind       string     `yaml:"kind"`
	Metadata   objectMeta `yaml:"metadata"`
	Spec       Route      `yaml:"spec"`
}

func LoadResources(path string) (*Resources, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open resource file: %w", err)
	}
	defer file.Close()

	resources := &Resources{Gateways: map[string]Gateway{}, Routes: map[string]Route{}}
	decoder := yaml.NewDecoder(file)
	legacy := false
	documents := 0
	for {
		var document yaml.Node
		err := decoder.Decode(&document)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("decode resource file: %w", err)
		}
		if len(document.Content) == 0 || len(document.Content[0].Content) == 0 {
			continue
		}
		documents++
		data, err := yaml.Marshal(document.Content[0])
		if err != nil {
			return nil, fmt.Errorf("decode resource document %d: %w", documents, err)
		}
		var header struct {
			APIVersion string `yaml:"apiVersion"`
			Kind       string `yaml:"kind"`
			Version    *int   `yaml:"version"`
		}
		if err := yaml.Unmarshal(data, &header); err != nil {
			return nil, fmt.Errorf("decode resource document %d: %w", documents, err)
		}
		if header.Version != nil {
			if documents != 1 {
				return nil, errors.New("aggregate manifest cannot be combined with resource documents")
			}
			var manifest Manifest
			if err := decodeKnownFields(data, &manifest); err != nil {
				return nil, fmt.Errorf("decode manifest: %w", err)
			}
			manifest.applyDefaults()
			if err := manifest.normalizeIdentityFiles(); err != nil {
				return nil, err
			}
			if err := manifest.Validate(); err != nil {
				return nil, err
			}
			resources.Gateways = manifest.Gateways
			resources.Routes = manifest.Routes
			legacy = true
			continue
		}
		if legacy {
			return nil, errors.New("aggregate manifest cannot contain multiple YAML documents")
		}
		if header.APIVersion != ResourceAPIVersion {
			return nil, fmt.Errorf("resource document %d: apiVersion must be %q", documents, ResourceAPIVersion)
		}
		switch header.Kind {
		case "Gateway":
			var resource gatewayResource
			if err := decodeKnownFields(data, &resource); err != nil {
				return nil, fmt.Errorf("decode Gateway document %d: %w", documents, err)
			}
			if err := addGatewayResource(resources, resource); err != nil {
				return nil, err
			}
		case "Route":
			var resource routeResource
			if err := decodeKnownFields(data, &resource); err != nil {
				return nil, fmt.Errorf("decode Route document %d: %w", documents, err)
			}
			if err := addRouteResource(resources, resource); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("resource document %d: unsupported kind %q", documents, header.Kind)
		}
	}
	if documents == 0 {
		return nil, errors.New("resource file is empty")
	}
	if legacy {
		for _, gatewayID := range sortedKeys(resources.Gateways) {
			resources.refs = append(resources.refs, ResourceRef{Kind: "Gateway", Name: gatewayID})
		}
		for _, routeID := range sortedKeys(resources.Routes) {
			resources.refs = append(resources.refs, ResourceRef{Kind: "Route", Name: routeID})
		}
	}
	return resources, nil
}

func (r *Resources) Refs() []ResourceRef {
	return append([]ResourceRef(nil), r.refs...)
}

func MergeResources(current *Manifest, overlay *Resources) (*Manifest, []string, error) {
	merged := cloneManifest(current)
	touched := map[string]struct{}{}
	for gatewayID, gateway := range overlay.Gateways {
		merged.Gateways[gatewayID] = gateway
		touched[gatewayID] = struct{}{}
	}
	for routeID, route := range overlay.Routes {
		if previous, ok := merged.Routes[routeID]; ok {
			touched[previous.Gateway] = struct{}{}
		}
		merged.Routes[routeID] = route
		touched[route.Gateway] = struct{}{}
	}
	merged.applyDefaults()
	if err := merged.normalizeIdentityFiles(); err != nil {
		return nil, nil, err
	}
	if err := merged.Validate(); err != nil {
		return nil, nil, err
	}
	return merged, sortedSet(touched), nil
}

func RemoveResources(current *Manifest, refs []ResourceRef, cascade bool) (*Manifest, []string, error) {
	remaining := cloneManifest(current)
	touched := map[string]struct{}{}
	deleteRoutes := map[string]struct{}{}
	deleteGateways := map[string]struct{}{}
	for _, ref := range refs {
		switch ref.Kind {
		case "Route":
			route, ok := remaining.Routes[ref.Name]
			if !ok {
				return nil, nil, fmt.Errorf("route %q is not managed", ref.Name)
			}
			deleteRoutes[ref.Name] = struct{}{}
			touched[route.Gateway] = struct{}{}
		case "Gateway":
			if _, ok := remaining.Gateways[ref.Name]; !ok {
				return nil, nil, fmt.Errorf("gateway %q is not managed", ref.Name)
			}
			deleteGateways[ref.Name] = struct{}{}
			touched[ref.Name] = struct{}{}
		default:
			return nil, nil, fmt.Errorf("unsupported resource kind %q", ref.Kind)
		}
	}
	for gatewayID := range deleteGateways {
		for routeID, route := range remaining.Routes {
			if route.Gateway != gatewayID {
				continue
			}
			if _, explicitlyDeleted := deleteRoutes[routeID]; explicitlyDeleted {
				continue
			}
			if !cascade {
				return nil, nil, fmt.Errorf("gateway %q still owns route %q; delete it first or use --cascade", gatewayID, routeID)
			}
			deleteRoutes[routeID] = struct{}{}
		}
	}
	for routeID := range deleteRoutes {
		delete(remaining.Routes, routeID)
	}
	for gatewayID := range deleteGateways {
		delete(remaining.Gateways, gatewayID)
	}
	if len(remaining.Gateways) == 0 {
		if len(remaining.Routes) != 0 {
			return nil, nil, errors.New("routes remain without a gateway")
		}
		return remaining, sortedSet(touched), nil
	}
	if err := remaining.Validate(); err != nil {
		return nil, nil, err
	}
	return remaining, sortedSet(touched), nil
}

func SelectGateways(manifest *Manifest, gatewayIDs []string) *Manifest {
	selected := &Manifest{Version: CurrentVersion, Gateways: map[string]Gateway{}, Routes: map[string]Route{}}
	wanted := make(map[string]struct{}, len(gatewayIDs))
	for _, gatewayID := range gatewayIDs {
		wanted[gatewayID] = struct{}{}
		if gateway, ok := manifest.Gateways[gatewayID]; ok {
			selected.Gateways[gatewayID] = gateway
		}
	}
	for routeID, route := range manifest.Routes {
		if _, ok := wanted[route.Gateway]; ok {
			selected.Routes[routeID] = route
		}
	}
	return selected
}

func addGatewayResource(resources *Resources, resource gatewayResource) error {
	if resource.Metadata.Name == "" {
		return errors.New("Gateway metadata.name must not be empty")
	}
	if _, exists := resources.Gateways[resource.Metadata.Name]; exists {
		return fmt.Errorf("duplicate Gateway %q", resource.Metadata.Name)
	}
	resources.Gateways[resource.Metadata.Name] = resource.Spec
	resources.refs = append(resources.refs, ResourceRef{Kind: "Gateway", Name: resource.Metadata.Name})
	return nil
}

func addRouteResource(resources *Resources, resource routeResource) error {
	if resource.Metadata.Name == "" {
		return errors.New("Route metadata.name must not be empty")
	}
	if _, exists := resources.Routes[resource.Metadata.Name]; exists {
		return fmt.Errorf("duplicate Route %q", resource.Metadata.Name)
	}
	resources.Routes[resource.Metadata.Name] = resource.Spec
	resources.refs = append(resources.refs, ResourceRef{Kind: "Route", Name: resource.Metadata.Name})
	return nil
}

func decodeKnownFields(data []byte, target any) error {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("multiple YAML documents are not allowed here")
		}
		return err
	}
	return nil
}

func cloneManifest(manifest *Manifest) *Manifest {
	clone := &Manifest{Version: CurrentVersion, Gateways: map[string]Gateway{}, Routes: map[string]Route{}}
	if manifest == nil {
		return clone
	}
	clone.Version = manifest.Version
	for gatewayID, gateway := range manifest.Gateways {
		clone.Gateways[gatewayID] = gateway
	}
	for routeID, route := range manifest.Routes {
		route.Domains = append([]string(nil), route.Domains...)
		route.Health.SuccessStatuses = append([]int(nil), route.Health.SuccessStatuses...)
		clone.Routes[routeID] = route
	}
	return clone
}

func sortedSet(values map[string]struct{}) []string {
	result := make([]string, 0, len(values))
	for value := range values {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}
